// Package app is taki's core: it queues godeez downloads as jobs and edits the
// tags of downloaded albums. The JSON API (internal/server) and the htmx UI
// (internal/ui) are thin HTTP layers over it.
package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
	"github.com/soerenschneider/taki/internal/catalog"
	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/credentials"
	"github.com/soerenschneider/taki/internal/deezer"
	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/godeez"
	"github.com/soerenschneider/taki/internal/library"
	"github.com/soerenschneider/taki/internal/metaflac"
	"github.com/soerenschneider/taki/internal/musicbrainz"
)

var (
	albumIDPattern = regexp.MustCompile(`^[0-9]+$`)
	tagNamePattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

// trackTags differ from track to track. Writing one value to every track of
// an album would destroy them, so UpdateMetadata refuses them; titles and
// track numbers are set per track with UpdateTracks.
var trackTags = []string{"TITLE", "TRACKNUMBER", "DISCNUMBER", "ISRC", "BPM", "KEY", "INITIALKEY"}

// measuredTags are measured from the audio by ReplayGain. A value typed in
// would be wrong, and one set for the whole album would destroy the
// tracks' own, so UpdateMetadata refuses them; ReplayGain writes them.
var measuredTags = []string{"REPLAYGAIN_TRACK_GAIN", "REPLAYGAIN_TRACK_PEAK", "REPLAYGAIN_ALBUM_GAIN", "REPLAYGAIN_ALBUM_PEAK", "REPLAYGAIN_REFERENCE_LOUDNESS"}

var arlPattern = regexp.MustCompile(`^[0-9A-Fa-f]{64,512}$`)

// DownloadOptions are the optional extras of a download. There is no quality
// option: albums are always downloaded as FLAC.
type DownloadOptions struct {
	BPM   bool
	Genre bool
}

type JobStatus string

const (
	// Waiting jobs wait for an ARL that can download FLAC: none is
	// configured, or the one in use was rejected or lost its premium
	// subscription. They are queued once the ARL checks out again.
	Waiting   JobStatus = "waiting"
	Queued    JobStatus = "queued"
	Running   JobStatus = "running"
	Succeeded JobStatus = "succeeded"
	Failed    JobStatus = "failed"
)

type Job struct {
	ID         string
	AlbumID    string
	Status     JobStatus
	Options    DownloadOptions
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
	Error      string
	Output     string
	// VerifiedFiles is the number of FLAC files that passed flac --test.
	VerifiedFiles int
	// Artist, Title and Cover (a URL) name the album as Deezer does,
	// looked up when the job is queued; Dir is its folder once downloaded,
	// and MovedTo where it went in the library. They name a job even once
	// the album has left the downloads.
	Artist, Title, Cover string
	Dir, MovedTo         string

	actor audit.Actor // who queued the job, for the audit log
}

// Name is how the job's album is called: by Deezer's artist and title,
// else its folder, else its Deezer ID.
func (j Job) Name() string {
	switch {
	case j.Title != "" && j.Artist != "":
		return j.Artist + " - " + j.Title
	case j.Title != "":
		return j.Title
	case j.Dir != "":
		return j.Dir
	}
	return "Deezer album " + j.AlbumID
}

// nameJob looks the job's album up on Deezer and keeps its artist, title
// and cover with the job. Without Deezer lookups, or when Deezer does not
// answer, the job keeps its folder or ID as its name.
func (a *App) nameJob(jobID, albumID string) {
	if a.deezer == nil {
		return
	}
	id, err := strconv.ParseInt(albumID, 10, 64)
	if err != nil {
		return
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	al, err := a.deezer.Album(ctx, id)
	if err != nil {
		log.Printf("job %s: name album %s: %v", jobID, albumID, err)
		return
	}
	a.mu.Lock()
	if j := a.jobs[jobID]; j != nil {
		j.Artist, j.Title, j.Cover = al.Artist.Name, al.Title, al.Cover
	}
	a.mu.Unlock()
	a.saveJobs()
}

// Done reports whether the job has finished, successfully or not.
func (j Job) Done() bool {
	return j.Status == Succeeded || j.Status == Failed
}

// Active reports whether the job is queued or running, so it is about to
// write or writing the album's folder; a waiting job is not.
func (j Job) Active() bool {
	return j.Status == Queued || j.Status == Running
}

type Album = library.Album

// Deps are the collaborators of an App.
type Deps struct {
	Runner      *godeez.Runner
	Library     *library.Library
	Tagger      metaflac.Tagger
	Tester      flac.Tester
	Credentials *credentials.Store
	// Collection is the permanent library; nil when none is configured.
	Collection *collection.Collection
	// CheckARL asks Deezer whom an ARL belongs to; nil means deezer.CheckARL.
	CheckARL func(ctx context.Context, arl string) (deezer.Account, error)
	// ARLCheckInterval is how often the ARL is checked in the background;
	// 0 disables the periodic checks.
	ARLCheckInterval time.Duration
	// Rules and RulesPath are the name rules and the file they are saved to.
	Rules     Rules
	RulesPath string
	// MusicBrainz looks up releases; nil when no contact is configured.
	MusicBrainz *musicbrainz.Client
	// Audit records every change; nil discards the records.
	Audit *audit.Log
	// Catalog indexes the library for browsing; nil when none is
	// configured.
	Catalog *catalog.Catalog
	// LibraryReadOnly refuses every change to albums already in the
	// library; moves into it still work.
	LibraryReadOnly bool
	// JobsPath is the file the jobs are kept in across restarts; empty
	// keeps them in memory only.
	JobsPath string
	// Deezer reads artists and discographies; nil turns the discography
	// and new release features off.
	Deezer *deezer.Catalog
	// StateDir keeps taki's own files, such as the Deezer artist matches
	// and found new releases; empty keeps them in memory only.
	StateDir string
	// ReleaseCheckInterval is how often the library's artists are checked
	// for new releases; 0 turns the checks off.
	ReleaseCheckInterval time.Duration
	// ReplayGain adds ReplayGain tags to albums moved into the library.
	ReplayGain bool
	// Monitor is told about downloads and failed changes, and makes the
	// library be checked after every index, for current metrics; nil
	// without metrics.
	Monitor Monitor
}

// App owns the job table and a single worker. Downloads run one at a time
// because godeez locks its download database (.tracks.db) for the whole run.
type App struct {
	runner     *godeez.Runner
	library    *library.Library
	tagger     metaflac.Tagger
	tester     flac.Tester
	creds      *credentials.Store
	collection *collection.Collection
	checkARL   func(ctx context.Context, arl string) (deezer.Account, error)
	queue      chan string

	mu     sync.Mutex
	jobs   map[string]*Job
	moving map[string]bool // album IDs being moved to the collection
	arl    arlState        // result of the latest ARL check
	rules  Rules

	rulesPath   string
	musicbrainz *musicbrainz.Client
	audit       *audit.Log
	catalog     *catalog.Catalog
	fixing      sync.Mutex // held while a library album is fixed
	readOnly    bool       // the library's albums are never changed
	counts      counts     // the latest library check's counts, for metrics
	monitor     Monitor    // nil without metrics
	dlDefaults  downloadDefaults
	replayGain  bool
	fixAll      fixAllState
	ctx         context.Context // the app's lifetime, for work outliving a request
	jobsPath    string
	jobsMu      sync.Mutex // serialises writes of the jobs file

	deezer     *deezer.Catalog
	deezerDir  string
	deezerMu   sync.Mutex           // guards artistRefs
	artistRefs map[string]artistRef // by collection.Key of the library name
	releases   releaseWatch

	arlTrigger chan struct{}
}

// New returns an App whose worker runs until ctx is cancelled. Cancelling
// ctx also stops the godeez process of the running job.
func New(ctx context.Context, deps Deps) *App {
	a := &App{
		runner:     deps.Runner,
		library:    deps.Library,
		tagger:     deps.Tagger,
		tester:     deps.Tester,
		creds:      deps.Credentials,
		collection: deps.Collection,
		checkARL:   deps.CheckARL,
		queue:      make(chan string, 1024),
		jobs:       make(map[string]*Job),
		moving:     make(map[string]bool),
		arlTrigger: make(chan struct{}, 1),

		rules:       deps.Rules,
		rulesPath:   deps.RulesPath,
		musicbrainz: deps.MusicBrainz,
		audit:       deps.Audit,
		catalog:     deps.Catalog,
		readOnly:    deps.LibraryReadOnly,
		jobsPath:    deps.JobsPath,
		deezer:      deps.Deezer,
		deezerDir:   deps.StateDir,
		monitor:     deps.Monitor,
		replayGain:  deps.ReplayGain,
		ctx:         ctx,
	}
	if a.monitor != nil {
		a.followIndex()
	}
	a.releases.interval, a.releases.trigger = deps.ReleaseCheckInterval, make(chan struct{}, 1)
	a.releases.startDelay, a.releases.poll = releaseStartDelay, 5*time.Second
	if a.checkARL == nil {
		a.checkARL = deezer.CheckARL
	}
	a.loadJobs()
	if a.releasesEnabled() {
		go a.watchReleases(ctx)
	}
	go a.work(ctx)
	go a.watchARL(ctx, deps.ARLCheckInterval)
	return a
}

// followIndex checks the library after every index, so that the counts
// metrics report follow the library, not only the library pages: one check
// per index, never one per scrape.
func (a *App) followIndex() {
	if a.catalog != nil {
		a.catalog.AfterScan(func() { _, _ = a.LibraryReport() })
	}
}

// Download queues a download of the album. While no ARL can download FLAC,
// the job waits instead and is queued once one can.
func (a *App) Download(ctx context.Context, albumID string, opts DownloadOptions) (Job, error) {
	if err := validateAlbumID(albumID); err != nil {
		return Job{}, err
	}

	job := &Job{
		ID:        rand.Text(),
		AlbumID:   albumID,
		Status:    Queued,
		Options:   opts,
		CreatedAt: time.Now().UTC(),
		actor:     audit.ActorOf(ctx),
	}

	defer a.saveJobs() // after the unlock below
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.moving[albumID] {
		return Job{}, errorf(Conflict, "album is being moved to the library")
	}
	if a.downloadsWait() {
		job.Status = Waiting
	} else {
		select {
		case a.queue <- job.ID:
		default:
			return Job{}, errorf(Conflict, "download queue is full")
		}
	}
	a.jobs[job.ID] = job
	go a.nameJob(job.ID, albumID)
	a.record(ctx, audit.Event{Action: "download.queued", AlbumID: albumID, JobID: job.ID,
		Data: map[string]bool{"bpm": opts.BPM, "genre": opts.Genre, "waiting": job.Status == Waiting}}, nil)
	return *job, nil
}

// CancelJob removes a job that has not started yet, waiting or queued.
func (a *App) CancelJob(ctx context.Context, id string) error {
	a.mu.Lock()
	job, ok := a.jobs[id]
	if !ok {
		a.mu.Unlock()
		return errorf(NotFound, "job not found")
	}
	if job.Status != Waiting && job.Status != Queued {
		a.mu.Unlock()
		return errorf(Conflict, "only a job that has not started yet can be removed")
	}
	// A queued job's ID stays in the queue; run skips it.
	delete(a.jobs, id)
	albumID := job.AlbumID
	a.mu.Unlock()
	a.saveJobs()
	a.record(ctx, audit.Event{Action: "download.cancelled", AlbumID: albumID, JobID: id}, nil)
	return nil
}

// DismissJob removes a failed job from the jobs. The audit log keeps its
// failure, and the album can be downloaded again.
func (a *App) DismissJob(ctx context.Context, id string) error {
	a.mu.Lock()
	job, ok := a.jobs[id]
	if !ok {
		a.mu.Unlock()
		return errorf(NotFound, "job not found")
	}
	if job.Status != Failed {
		a.mu.Unlock()
		return errorf(Conflict, "only a failed job can be dismissed")
	}
	delete(a.jobs, id)
	albumID := job.AlbumID
	a.mu.Unlock()
	a.saveJobs()
	a.record(ctx, audit.Event{Action: "download.dismissed", AlbumID: albumID, JobID: id}, nil)
	return nil
}

// startWaiting queues the waiting jobs, oldest first, once downloads need
// not wait any longer. Jobs the full queue has no room for keep waiting.
func (a *App) startWaiting() {
	a.mu.Lock()
	if a.downloadsWait() {
		a.mu.Unlock()
		return
	}
	var waiting []*Job
	for _, j := range a.jobs {
		if j.Status == Waiting {
			waiting = append(waiting, j)
		}
	}
	slices.SortFunc(waiting, func(x, y *Job) int { return x.CreatedAt.Compare(y.CreatedAt) })
	started := 0
	for _, j := range waiting {
		select {
		case a.queue <- j.ID:
			j.Status = Queued
			started++
		default:
		}
	}
	a.mu.Unlock()
	if started > 0 {
		log.Printf("queued %s that waited for a usable ARL", plural(started, "download"))
		a.saveJobs()
	}
}

func (a *App) Job(id string) (Job, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	job, ok := a.jobs[id]
	if !ok {
		return Job{}, errorf(NotFound, "job not found")
	}
	return *job, nil
}

// Jobs returns all jobs, newest first.
func (a *App) Jobs() []Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	jobs := make([]Job, 0, len(a.jobs))
	for _, job := range a.jobs {
		jobs = append(jobs, *job)
	}
	slices.SortFunc(jobs, func(x, y Job) int { return y.CreatedAt.Compare(x.CreatedAt) })
	return jobs
}

// Albums returns the albums downloaded by this server, sorted by directory.
func (a *App) Albums() []Album {
	return a.library.Albums()
}

func (a *App) Album(albumID string) (Album, error) {
	if err := validateAlbumID(albumID); err != nil {
		return Album{}, err
	}
	album, ok := a.library.Album(albumID)
	if !ok {
		return Album{}, errorf(NotFound, "album has not been downloaded")
	}
	return album, nil
}

// AlbumTags returns the tags of the album's first FLAC file. Album-level tags
// such as ALBUM or GENRE are normally the same on every track.
func (a *App) AlbumTags(ctx context.Context, albumID string) (map[string][]string, error) {
	files, err := a.flacFiles(albumID)
	if err != nil {
		return nil, err
	}
	return a.tagger.Tags(ctx, files[0])
}

type MetadataResult struct {
	Files   []string // relative to the download directory, after any renames
	Tags    map[string]string
	Renamed []Rename // the artist is part of the file names
}

// UpdateMetadata replaces each named tag on every FLAC file of the album.
// Tag names are case-insensitive; an empty value removes the tag.
func (a *App) UpdateMetadata(ctx context.Context, albumID string, tags map[string]string) (MetadataResult, error) {
	if err := validateAlbumID(albumID); err != nil {
		return MetadataResult{}, err
	}
	upper, err := albumTags(tags)
	if err != nil {
		return MetadataResult{}, err
	}
	af, err := a.downloadFiles(albumID)
	if err != nil {
		return MetadataResult{}, err
	}
	return a.setAlbumTags(ctx, af, upper)
}

// albumTags checks tags to set on a whole album and upper-cases their
// names, so that "genre" and "GENRE" in one request cannot both be written.
func albumTags(tags map[string]string) (map[string]string, error) {
	if len(tags) == 0 {
		return nil, errorf(Invalid, "tags must not be empty")
	}
	upper := make(map[string]string, len(tags))
	for name, value := range tags {
		if !tagNamePattern.MatchString(name) {
			return nil, errorf(Invalid, "invalid tag name %q", name)
		}
		u := strings.ToUpper(name)
		if slices.Contains(measuredTags, u) {
			return nil, errorf(Invalid, "%s is measured from the audio by ReplayGain and cannot be edited", u)
		}
		if slices.Contains(trackTags, u) {
			return nil, errorf(Invalid, "%s differs per track and cannot be set for the whole album", u)
		}
		if _, dup := upper[u]; dup {
			return nil, errorf(Invalid, "tag %s given more than once", u)
		}
		upper[u] = value
	}
	return upper, nil
}

// setAlbumTags sets checked tags on every track of the album and renames
// the files when the artist changes.
func (a *App) setAlbumTags(ctx context.Context, af albumFiles, tags map[string]string) (MetadataResult, error) {
	tracks, err := a.readTracksIn(ctx, af) // for the audit log's old values
	if err != nil {
		return MetadataResult{}, err
	}
	writes := make(map[string]map[string]string, len(tracks))
	for _, t := range tracks {
		writes[t.File] = tags
	}
	renames := af.planned(renamesAfter(tracks, tags))
	err = a.tagger.SetTags(ctx, af.files, tags)
	if err == nil && len(renames) > 0 {
		if err = renameIn(af.root, renames); err != nil && KindOf(err) == Internal {
			err = fmt.Errorf("tags written, but renaming the files failed: %w", err)
		}
	}
	if changes := tagChanges(tracks, writes); len(changes) > 0 || err != nil {
		a.record(ctx, af.event("tags.set", map[string]any{"changes": changes, "renames": renames}), err)
	}
	if err != nil {
		log.Printf("album %s: %v", af.name(), err)
		return MetadataResult{}, err
	}

	renamed := make(map[string]string, len(renames))
	for _, r := range renames {
		renamed[r.From] = r.To
	}
	rel := make([]string, len(af.files))
	for i, f := range af.files {
		rel[i] = af.rel(f)
		if to, ok := renamed[rel[i]]; ok {
			rel[i] = to
		}
	}
	return MetadataResult{Files: rel, Tags: tags, Renamed: renames}, nil
}

// renamesAfter plans the file renames that setting tags on every track
// calls for: the artist is part of the file names. It returns nil when the
// tags leave the names alone, or when the names cannot be planned yet, e.g.
// while track numbers are missing; the move into the library renames the
// files at the latest.
func renamesAfter(tracks []Track, tags map[string]string) []Rename {
	_, artist := tags["ARTIST"]
	_, albumArtist := tags["ALBUMARTIST"]
	if !artist && !albumArtist {
		return nil
	}
	infos := make([]TrackInfo, len(tracks))
	for i, t := range tracks {
		after := Track{File: t.File, Tags: maps.Clone(t.Tags)}
		for name, value := range tags {
			after.Tags[name] = []string{value}
			if value == "" {
				delete(after.Tags, name)
			}
		}
		infos[i] = after.Info()
	}
	renames, err := PlanNames(infos)
	if err != nil {
		return nil
	}
	return renames
}

type Track struct {
	File string // relative to the download directory
	Tags map[string][]string
}

// Tag returns the values of the named tag joined with "; ".
func (t Track) Tag(name string) string {
	return strings.Join(t.Tags[name], "; ")
}

func (t Track) number(tag string) int {
	// TRACKNUMBER may be written as "3/12".
	n, _ := strconv.Atoi(strings.SplitN(t.Tag(tag), "/", 2)[0])
	return n
}

// Tracks returns the album's FLAC tracks with their tags, in disc and track
// order.
func (a *App) Tracks(ctx context.Context, albumID string) ([]Track, error) {
	files, err := a.flacFiles(albumID)
	if err != nil {
		return nil, err
	}
	return a.readTracks(ctx, files)
}

// readTracks reads downloaded files; see readTracksIn.
func (a *App) readTracks(ctx context.Context, files []string) ([]Track, error) {
	return a.readTracksIn(ctx, albumFiles{root: a.library.Path(""), files: files})
}

// readTracksIn reads the tags of an album's files, in disc and track order.
func (a *App) readTracksIn(ctx context.Context, af albumFiles) ([]Track, error) {
	tracks := make([]Track, len(af.files))
	for i, f := range af.files {
		tags, err := a.tagger.Tags(ctx, f)
		if err != nil {
			return nil, err
		}
		tracks[i] = Track{File: af.rel(f), Tags: tags}
	}
	// Files are sorted by name already, which breaks the remaining ties.
	slices.SortStableFunc(tracks, func(x, y Track) int {
		if c := cmp.Compare(x.number("DISCNUMBER"), y.number("DISCNUMBER")); c != 0 {
			return c
		}
		return cmp.Compare(x.number("TRACKNUMBER"), y.number("TRACKNUMBER"))
	})
	return tracks, nil
}

// flacFiles returns the album's FLAC files, refusing while it is downloading
// or being moved.
func (a *App) flacFiles(albumID string) ([]string, error) {
	if err := validateAlbumID(albumID); err != nil {
		return nil, err
	}
	if a.downloading(albumID) {
		return nil, errorf(Conflict, "album is being downloaded or moved")
	}
	return a.albumFLACFiles(albumID)
}

// albumFiles are the FLAC files of an album being edited: a download or an
// album of the library. Track.File is relative to root.
type albumFiles struct {
	root  string   // the download directory or the library
	dir   string   // the album folder, absolute
	files []string // absolute, sorted
	// albumID is set for a download; library is the album's path in the
	// library otherwise.
	albumID, library string
}

// downloadFiles returns the files of a downloaded album, refusing while it
// is downloading or being moved.
func (a *App) downloadFiles(albumID string) (albumFiles, error) {
	files, err := a.flacFiles(albumID)
	if err != nil {
		return albumFiles{}, err
	}
	album, _ := a.library.Album(albumID)
	return albumFiles{root: a.library.Path(""), dir: a.library.Path(album.Dir), files: files, albumID: albumID}, nil
}

// rel returns an absolute path relative to the root, slash-separated.
func (af albumFiles) rel(p string) string {
	rel, err := filepath.Rel(af.root, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}

// path returns the absolute path of a file relative to the root.
func (af albumFiles) path(file string) string {
	return filepath.Join(af.root, filepath.FromSlash(file))
}

// name names the album in log messages: "album <name>: ...".
func (af albumFiles) name() string {
	if af.library != "" {
		return af.library
	}
	return af.albumID
}

// planned leaves out, for a library album, the renames of files whose names
// the library check accepts already; see misnamed. Downloads are always
// named by the scheme.
func (af albumFiles) planned(renames []Rename) []Rename {
	if af.library == "" {
		return renames
	}
	return misnamed(renames)
}

// event is the audit event of a change to the album. Changes to library
// albums are recorded as "library.<action>".
func (af albumFiles) event(action string, data map[string]any) audit.Event {
	if af.library != "" {
		return audit.Event{Action: "library." + action, Album: af.library, Data: data}
	}
	return audit.Event{Action: action, AlbumID: af.albumID, Data: data}
}

// albumFLACFiles is flacFiles without the busy check, for the move itself.
func (a *App) albumFLACFiles(albumID string) ([]string, error) {
	files, err := a.library.FLACFiles(albumID)
	if errors.Is(err, library.ErrUnknownAlbum) {
		return nil, errorf(NotFound, "album has not been downloaded")
	}
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errorf(Conflict, "album has no FLAC files; download it with quality flac")
	}
	return files, nil
}

// downloading reports whether a job for the album is queued or running, or
// the album is being moved.
func (a *App) downloading(albumID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.moving[albumID] {
		return true
	}
	for _, job := range a.jobs {
		if job.AlbumID == albumID && job.Active() {
			return true
		}
	}
	return false
}

func (a *App) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-a.queue:
			a.run(ctx, id)
		}
	}
}

func (a *App) run(ctx context.Context, id string) {
	a.mu.Lock()
	job := a.jobs[id]
	if job == nil || job.Status != Queued { // cancelled
		a.mu.Unlock()
		return
	}
	// The ARL may have become unusable since the job was queued.
	if a.downloadsWait() {
		job.Status = Waiting
		a.mu.Unlock()
		a.saveJobs()
		return
	}
	started := time.Now().UTC()
	job.Status = Running
	job.StartedAt = &started
	albumID, options := job.AlbumID, job.Options
	opts := godeez.Options(options)
	// The job's events belong to whoever queued it.
	auditCtx := audit.WithActor(ctx, job.actor)
	a.mu.Unlock()
	a.saveJobs()
	defer a.saveJobs() // once finished, after the unlock at the end

	log.Printf("job %s: downloading album %s", id, albumID)
	arl := a.creds.ARL()
	res, err := a.runner.DownloadAlbum(ctx, arl, albumID, opts)
	if err != nil {
		if verdict, msg := arlFailure(res.Output); verdict != "" && a.arlFailed(arl, verdict, msg) {
			// Nothing was downloaded: godeez checks the account first.
			a.mu.Lock()
			job.Status, job.StartedAt = Waiting, nil
			a.mu.Unlock()
			log.Printf("job %s: waits for a usable ARL: %s", id, msg)
			return
		}
	}
	output := cleanOutput(res.Output, arl)
	verified := 0
	if err == nil {
		var report string
		verified, report, err = a.verify(ctx, res)
		output += "\n\n" + report
		if err != nil {
			// Only verified albums stay in the library, so files that fail
			// on a re-download also hide an album that used to pass.
			if ferr := a.library.Forget(albumID); ferr != nil {
				log.Printf("job %s: forget album: %v", id, ferr)
			}
		}
	}
	if err == nil {
		err = a.library.Record(albumID, res.AlbumDir)
		a.mu.Lock()
		job.Dir = res.AlbumDir
		a.mu.Unlock()
	}
	data := map[string]any{"verifiedFiles": verified}
	if res.AlbumDir != "" {
		data["dir"] = res.AlbumDir
	}
	if err == nil {
		output += a.saveDownloadedCover(res.AlbumDir, data)
	}
	a.record(auditCtx, audit.Event{Action: "download.finished", AlbumID: albumID, JobID: id, Data: data}, err)
	if err == nil && a.Rules().AutoApply {
		var report string
		report, err = a.applyRules(auditCtx, albumID, id)
		output += report
	}
	if err == nil {
		// Kept with the album, as the job is gone once taki restarts. A
		// failure here leaves the download intact.
		text := downloadLog(albumID, options, started, time.Now(), output)
		if werr := a.saveDownloadLog(res.AlbumDir, text); werr != nil {
			log.Printf("job %s: save %s: %v", id, DownloadLogName, werr)
			output += fmt.Sprintf("\n=== Report ===\nsaving this report as %s failed: %v\n", DownloadLogName, werr)
		} else {
			output += fmt.Sprintf("\n=== Report ===\nsaved this report as %s\n", DownloadLogName)
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	finishedAt := time.Now().UTC()
	job.FinishedAt = &finishedAt
	job.Output = output
	if err != nil {
		job.Status = Failed
		if a.monitor != nil {
			a.monitor.DownloadFinished(false)
		}
		job.Error = err.Error()
		if ctx.Err() != nil {
			job.Error = interrupted // taki is stopping
		}
		log.Printf("job %s: %v", id, err)
		return
	}
	job.Status = Succeeded
	if a.monitor != nil {
		a.monitor.DownloadFinished(true)
	}
	job.VerifiedFiles = verified
	log.Printf("job %s: saved and verified %d FLAC files in %s", id, verified, res.AlbumDir)
}

// verify checks a finished godeez run: no track failed, the album folder
// holds exactly one FLAC file per track and nothing else (but the extras
// library.AllowedExtra accepts, such as rip logs), and every file
// passes flac --test. It reports all problems, not just the first, and
// returns a log of the checks for the job output.
func (a *App) verify(ctx context.Context, res godeez.Result) (int, string, error) {
	var problems []string
	var report strings.Builder
	report.WriteString("=== Verification ===\n")

	if res.Failed > 0 {
		problems = append(problems, fmt.Sprintf("godeez failed %s, e.g. because Deezer has no FLAC version", plural(res.Failed, "track")))
	}

	files, other, err := a.library.Contents(res.AlbumDir)
	if err != nil {
		return 0, report.String(), err
	}
	for _, f := range other {
		problems = append(problems, fmt.Sprintf("not a FLAC file: %s", a.library.Rel(f)))
	}
	// Skipped tracks count as expected: godeez skips tracks it already
	// downloaded, which are in the folder, but also tracks Deezer cannot
	// serve, which are not. Requiring a file for each catches the latter.
	if expected := res.Downloaded + res.Skipped; len(files) != expected {
		problems = append(problems, fmt.Sprintf(
			"expected %s (one per track), found %d; godeez skips tracks Deezer cannot serve, see its output",
			plural(expected, "FLAC file"), len(files)))
	}

	verified := 0
	for _, f := range files {
		rel := a.library.Rel(f)
		if err := a.tester.Test(ctx, f); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rel, err))
			fmt.Fprintf(&report, "FAIL %s\n", rel)
			continue
		}
		verified++
		fmt.Fprintf(&report, "ok   %s\n", rel)
	}

	if len(problems) > 0 {
		fmt.Fprintf(&report, "%s\n", plural(len(problems), "problem"))
		return 0, report.String(), errorf(Internal, "verification failed: %s", strings.Join(problems, "; "))
	}
	fmt.Fprintf(&report, "all %s passed\n", plural(verified, "FLAC file"))
	return verified, report.String(), nil
}

// saveDownloadedCover saves the cover of a verified download as a file in
// its folder and returns a line for the job output. Failing to is reported,
// but does not fail the download: the tracks are fine.
func (a *App) saveDownloadedCover(dir string, data map[string]any) string {
	name, _, err := a.saveUniformCover(dir)
	switch {
	case err != nil:
		log.Printf("album folder %s: save cover file: %v", dir, err)
		return fmt.Sprintf("\n=== Cover ===\nsaving the cover as a file failed: %v\n", err)
	case name == "":
		return "\n=== Cover ===\nno cover file saved: the tracks' covers differ or are missing\n"
	}
	data["coverFile"] = name
	return fmt.Sprintf("\n=== Cover ===\nsaved the cover as %s\n", name)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// ARLStatus reports where the ARL in use comes from, never the ARL itself.
func (a *App) ARLStatus() credentials.Status {
	return a.creds.Status()
}

// SetARL checks the cookie with Deezer and saves it. FLAC needs a premium
// account, so a cookie of a free account is refused.
func (a *App) SetARL(ctx context.Context, arl string) (credentials.Status, error) {
	if !arlPattern.MatchString(arl) {
		return credentials.Status{}, errorf(Invalid, "an ARL is 64 to 512 hexadecimal characters")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	acct, err := a.checkARL(ctx, arl)
	switch {
	case errors.Is(err, deezer.ErrInvalidARL):
		return credentials.Status{}, errorf(Rejected, "%v", err)
	case err != nil:
		return credentials.Status{}, errorf(Upstream, "%v", err)
	case !acct.Premium:
		return credentials.Status{}, errorf(Rejected, "Deezer account %q has no premium subscription, which FLAC downloads require", acct.Name)
	}

	if err := a.creds.Save(arl, acct); err != nil {
		return credentials.Status{}, fmt.Errorf("save ARL: %w", err)
	}
	a.recordARL(arl, acct)
	a.startWaiting()
	a.record(ctx, audit.Event{Action: "arl.set", Data: map[string]any{"accountId": acct.ID, "accountName": acct.Name}}, nil)
	log.Printf("saved ARL of Deezer account %d (%s)", acct.ID, acct.Name)
	return a.creds.Status(), nil
}

// DeleteARL removes the saved ARL.
func (a *App) DeleteARL(ctx context.Context) (credentials.Status, error) {
	if err := a.creds.Delete(); err != nil {
		return credentials.Status{}, fmt.Errorf("delete ARL: %w", err)
	}
	a.record(ctx, audit.Event{Action: "arl.deleted"}, nil)
	a.requestARLCheck() // DEEZER_ARL, if set, applies again and is unchecked
	return a.creds.Status(), nil
}

func validateAlbumID(id string) error {
	if !albumIDPattern.MatchString(id) {
		return errorf(Invalid, "album ID must be numeric")
	}
	return nil
}

// Kind classifies errors caused by the request, so each HTTP layer can map
// them to a status code. Errors without a Kind are internal.
type Kind int

const (
	Internal Kind = iota
	Invalid
	NotFound
	Conflict
	Rejected // well-formed, but refused, e.g. an ARL Deezer does not accept
	Upstream // Deezer could not be reached
)

type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func errorf(kind Kind, format string, args ...any) error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}

// KindOf returns the Kind of err, or Internal.
func KindOf(err error) Kind {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind
	}
	return Internal
}

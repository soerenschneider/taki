package ui

import (
	"context"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/soerenschneider/taki/internal/app"
)

// jobView is a download job as the downloads page shows it: named by its
// album once it is downloaded, with its cover.
type jobView struct {
	app.Job
	Art downloadArt
	// Problem is why a failed job failed, in godeez's own words when its
	// output says so; Error has the whole message.
	Problem string
	// Gone is set when a finished download is no longer among the
	// downloads, e.g. after a move into the library.
	Gone bool
}

// downloadArt is a downloaded album as a card: godeez names its folder
// "<artist> - <album>".
type downloadArt struct {
	ID, Dir, Artist, Title string
	Cover                  string // URL; empty when there is none
	Initial                string
	Hue                    int
}

// Started is when the job started running, or was queued.
func (v jobView) Started() time.Time {
	if v.StartedAt != nil {
		return *v.StartedAt
	}
	return v.CreatedAt
}

func (u *UI) jobView(ctx context.Context, j app.Job) jobView {
	return u.jobViewWith(ctx, j, nil)
}

// jobViewWith is jobView with the downloaded albums' cards at hand, keyed
// by album ID, so a page that shows both reads each album once. With nil
// arts the album is looked up.
func (u *UI) jobViewWith(ctx context.Context, j app.Job, arts map[string]downloadArt) jobView {
	// The job's own names, from Deezer or its folder, until the album is
	// in the downloads; then the folder and the tracks' cover.
	v := jobView{Job: j, Art: downloadArt{ID: j.AlbumID, Title: j.Title, Artist: j.Artist, Cover: j.Cover}}
	if v.Art.Title == "" && j.Dir != "" {
		v.Art.Title = j.Dir
		if artist, title, ok := strings.Cut(j.Dir, " - "); ok {
			v.Art.Artist, v.Art.Title = artist, title
		}
	}
	if v.Art.Title == "" {
		v.Art.Title = "Deezer album " + j.AlbumID
	}
	_, v.Art.Hue = initialAndHue(j.AlbumID, "")
	v.Art.Initial = "♪"
	if j.Status == app.Succeeded {
		art, ok := arts[j.AlbumID]
		if arts == nil {
			album, err := u.app.Album(j.AlbumID)
			if ok = err == nil; ok {
				art = u.downloadArt(ctx, album)
			}
		}
		if ok {
			if art.Cover == "" {
				art.Cover = v.Art.Cover
			}
			v.Art = art
		} else {
			v.Gone = true
		}
	}
	if j.Status == app.Failed {
		v.Problem = jobProblem(j)
	}
	return v
}

// recentDownloads is how long a finished download stays on the downloads
// page. The log keeps it for good.
const recentDownloads = 7 * 24 * time.Hour

// jobList is the downloads page's jobs: those still to come apart from
// those done.
type jobList struct {
	// Upcoming are running, queued, then saved for later, in the order
	// they start.
	Upcoming []jobView
	// Recent are finished, newest first, without downloads that finished
	// longer than recentDownloads ago; Older counts those.
	Recent []jobView
	Older  int
}

// jobList sorts the jobs as of now; see jobViewWith for arts.
func (u *UI) jobList(ctx context.Context, arts map[string]downloadArt, now time.Time) jobList {
	upcoming, recent, older := groupJobs(u.app.Jobs(), now)
	l := jobList{Older: older}
	for _, j := range upcoming {
		l.Upcoming = append(l.Upcoming, u.jobViewWith(ctx, j, arts))
	}
	for _, j := range recent {
		l.Recent = append(l.Recent, u.jobViewWith(ctx, j, arts))
	}
	return l
}

// groupJobs splits jobs, newest first, as jobList shows them.
func groupJobs(jobs []app.Job, now time.Time) (upcoming, recent []app.Job, older int) {
	for _, j := range jobs {
		switch {
		case !j.Done():
			upcoming = append(upcoming, j)
		case j.Status == app.Succeeded && j.FinishedAt != nil && now.Sub(*j.FinishedAt) > recentDownloads:
			older++
		default:
			recent = append(recent, j)
		}
	}
	rank := map[app.JobStatus]int{app.Running: 0, app.Queued: 1, app.Waiting: 2}
	slices.SortStableFunc(upcoming, func(x, y app.Job) int {
		if r := rank[x.Status] - rank[y.Status]; r != 0 {
			return r
		}
		return x.CreatedAt.Compare(y.CreatedAt)
	})
	return upcoming, recent, older
}

// downloadArt describes a downloaded album, with the cover most of its
// tracks carry.
func (u *UI) downloadArt(_ context.Context, album app.Album) downloadArt {
	a := downloadArt{ID: album.ID, Dir: album.Dir, Title: album.Dir}
	if artist, title, ok := strings.Cut(album.Dir, " - "); ok {
		a.Artist, a.Title = artist, title
	}
	if id, err := u.app.AlbumCoverID(album.ID); err == nil && id != "" {
		a.Cover = "/albums/" + album.ID + "/covers/" + id
	}
	a.Initial, a.Hue = initialAndHue(a.Title, a.Artist)
	return a
}

// initialAndHue are the letter and color of a placeholder cover.
func initialAndHue(title, artist string) (string, int) {
	initial := ""
	for _, r := range title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			initial = strings.ToUpper(string(r))
			break
		}
	}
	h := fnv.New32a()
	h.Write([]byte(artist + "/" + title))
	return initial, int(h.Sum32() % 360)
}

// jobProblem picks the line of godeez's output that says what went wrong,
// as "godeez … exit status 1" says little.
func jobProblem(j app.Job) string {
	lines := strings.Split(j.Output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		lower := strings.ToLower(l)
		if strings.HasPrefix(lower, "failed:") {
			continue // the summary's count, e.g. "Failed: 0"
		}
		if strings.HasPrefix(lower, "error") || strings.Contains(lower, "failed") {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(l, "Error:"), "error:"))
		}
	}
	return j.Error
}

// downloadHero is the head of a downloaded album's page, from its saved
// tags: those of the first track, as album tags are normally the same on
// every track.
type downloadHero struct {
	Title, Artist, Year, Genre string
	Tracks                     int
}

func (u *UI) downloadHero(ctx context.Context, album app.Album) downloadHero {
	h := downloadHero{Title: album.Dir}
	if artist, title, ok := strings.Cut(album.Dir, " - "); ok {
		h.Artist, h.Title = artist, title
	}
	tracks, err := u.app.Tracks(ctx, album.ID)
	if err != nil || len(tracks) == 0 {
		return h
	}
	t := tracks[0]
	h.Tracks = len(tracks)
	if v := t.Tag("ALBUM"); v != "" {
		h.Title = v
	}
	if v := t.Tag("ALBUMARTIST"); v != "" {
		h.Artist = v
	} else if v := t.Tag("ARTIST"); v != "" {
		h.Artist = v
	}
	if m := yearPattern.FindString(t.Tag("DATE")); m != "" {
		h.Year = m
	}
	h.Genre = t.Tag("GENRE")
	return h
}

// yearPattern is the year a date tag starts with.
var yearPattern = regexp.MustCompile(`^[0-9]{4}`)

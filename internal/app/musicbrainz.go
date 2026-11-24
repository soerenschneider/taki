package app

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/soerenschneider/taki/internal/collection"
	"github.com/soerenschneider/taki/internal/flac"
	"github.com/soerenschneider/taki/internal/musicbrainz"
)

// mbCandidates is how many releases are looked up in detail.
const mbCandidates = 3

// MBCandidate is a MusicBrainz release that may be the album, with the tags
// it would give it. Nothing is written: the proposals are for review.
type MBCandidate struct {
	ReleaseID, Title, Artist, Date, Country, Label, Status, Type, Format string
	TrackCount                                                           int
	// MatchedBy says how tracks were matched: "isrc" or "name".
	MatchedBy string
	// Matched is the number of the album's tracks found on the release.
	Matched int
	// AlbumTags are album-wide tags as MusicBrainz has them, after the name
	// rules. Tags MusicBrainz has no value for are left out.
	AlbumTags map[string]string
	// Genres are MusicBrainz's genres, most voted first; Genre is the
	// suggestion made from them.
	Genres []string
	Genre  string
	Tracks []MBTrack
	// Notes explain proposals that were left out, e.g. artists that differ
	// per track.
	Notes []string
}

// MBTrack is the proposal for one of the album's tracks.
type MBTrack struct {
	File      string
	Matched   bool
	Title     string
	Number    int
	Disc      int
	Recording string
	// LengthDiff is the release's length minus the file's; zero if unknown.
	LengthDiff time.Duration
}

// MusicBrainzEnabled reports whether lookups are configured.
func (a *App) MusicBrainzEnabled() bool { return a.musicbrainz != nil }

// LookupMusicBrainz finds releases matching the album, best first.
func (a *App) LookupMusicBrainz(ctx context.Context, albumID string) ([]MBCandidate, error) {
	if a.musicbrainz == nil {
		return nil, errorf(Conflict, "MusicBrainz lookups are off; set musicbrainzContact in the config")
	}
	tracks, err := a.Tracks(ctx, albumID)
	if err != nil {
		return nil, err
	}

	var isrcs []string
	for _, t := range tracks {
		if isrc := strings.ToUpper(strings.TrimSpace(t.Tag("ISRC"))); isrc != "" && !slices.Contains(isrcs, isrc) {
			isrcs = append(isrcs, isrc)
		}
	}

	var ids []string
	matchedBy := "isrc"
	if len(isrcs) > 0 {
		ids, err = a.releasesByISRC(ctx, isrcs, len(tracks))
	}
	if err == nil && len(ids) == 0 {
		matchedBy = "name"
		v := valuesOf(tracks)
		artist := v.AlbumArtist
		if artist == "" {
			artist = v.Artist
		}
		if v.Album == "" {
			return nil, errorf(Invalid, "the album has no ISRCs and no album title to search by")
		}
		ids, err = a.releasesByName(ctx, artist, v.Album, len(tracks))
	}
	if err != nil {
		return nil, mbError(err)
	}

	lengths := make([]time.Duration, len(tracks))
	for i, t := range tracks {
		lengths[i], _ = flac.Duration(a.trackPath(t))
	}

	var out []MBCandidate
	for _, id := range ids {
		rel, err := a.musicbrainz.Release(ctx, id)
		if err != nil {
			return nil, mbError(err)
		}
		out = append(out, a.candidate(rel, tracks, lengths, matchedBy))
	}
	// Deezer sells digital releases, so among equal matches the digital
	// release is the likeliest source.
	digital := func(c MBCandidate) int {
		if strings.Contains(c.Format, "Digital Media") {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(x, y MBCandidate) int {
		if c := cmp.Compare(y.Matched, x.Matched); c != 0 {
			return c
		}
		if c := cmp.Compare(abs(x.TrackCount-len(tracks)), abs(y.TrackCount-len(tracks))); c != 0 {
			return c
		}
		return cmp.Compare(digital(x), digital(y))
	})
	return out, nil
}

func mbError(err error) error {
	if errors.Is(err, musicbrainz.ErrUnavailable) {
		return errorf(Upstream, "%v", err)
	}
	return err
}

// releasesByISRC ranks the releases containing the album's recordings by how
// many of them they contain, then by how close their track count is, then
// official albums first.
func (a *App) releasesByISRC(ctx context.Context, isrcs []string, trackCount int) ([]string, error) {
	recs, err := a.musicbrainz.RecordingsByISRC(ctx, isrcs)
	if err != nil {
		return nil, err
	}
	type score struct {
		ref  musicbrainz.ReleaseRef
		hits map[string]bool
	}
	scores := map[string]*score{}
	for _, rec := range recs {
		var ours []string
		for _, i := range rec.ISRCs {
			if slices.Contains(isrcs, strings.ToUpper(i)) {
				ours = append(ours, strings.ToUpper(i))
			}
		}
		for _, rel := range rec.Releases {
			s, ok := scores[rel.ID]
			if !ok {
				s = &score{ref: rel, hits: map[string]bool{}}
				scores[rel.ID] = s
			}
			for _, i := range ours {
				s.hits[i] = true
			}
		}
	}
	ranked := make([]*score, 0, len(scores))
	for _, s := range scores {
		ranked = append(ranked, s)
	}
	slices.SortFunc(ranked, func(x, y *score) int {
		if c := cmp.Compare(len(y.hits), len(x.hits)); c != 0 {
			return c
		}
		if c := cmp.Compare(abs(x.ref.TrackCount-trackCount), abs(y.ref.TrackCount-trackCount)); c != 0 {
			return c
		}
		if c := cmp.Compare(rank(x.ref), rank(y.ref)); c != 0 {
			return c
		}
		return cmp.Compare(x.ref.ID, y.ref.ID)
	})
	return topIDs(ranked, func(s *score) string { return s.ref.ID }), nil
}

func (a *App) releasesByName(ctx context.Context, artist, album string, trackCount int) ([]string, error) {
	refs, err := a.musicbrainz.SearchReleases(ctx, artist, album)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(refs, func(x, y musicbrainz.ReleaseRef) int {
		if c := cmp.Compare(y.Score, x.Score); c != 0 {
			return c
		}
		if c := cmp.Compare(abs(x.TrackCount-trackCount), abs(y.TrackCount-trackCount)); c != 0 {
			return c
		}
		return cmp.Compare(rank(x), rank(y))
	})
	return topIDs(refs, func(r musicbrainz.ReleaseRef) string { return r.ID }), nil
}

func topIDs[T any](items []T, id func(T) string) []string {
	var ids []string
	for i := 0; i < len(items) && i < mbCandidates; i++ {
		ids = append(ids, id(items[i]))
	}
	return ids
}

// rank orders official albums before other releases.
func rank(r musicbrainz.ReleaseRef) int {
	n := 0
	if r.Status != "Official" {
		n += 2
	}
	if r.ReleaseGroup.PrimaryType != "Album" {
		n++
	}
	return n
}

func (a *App) candidate(rel *musicbrainz.Release, tracks []Track, lengths []time.Duration, matchedBy string) MBCandidate {
	rules := a.Rules()
	c := MBCandidate{
		ReleaseID: rel.ID, Title: rel.Title, Artist: musicbrainz.CreditString(rel.ArtistCredit),
		Date: rel.Date, Country: rel.Country, Status: rel.Status, Type: rel.ReleaseGroup.PrimaryType,
		MatchedBy: matchedBy, AlbumTags: map[string]string{},
	}
	for _, li := range rel.LabelInfo {
		if li.Label != nil && li.Label.Name != "" && li.Label.Name != "[no label]" {
			c.Label = li.Label.Name
			break
		}
	}
	var formats []string
	var mbTracks []mbTrack
	for _, m := range rel.Media {
		if m.Format != "" && !slices.Contains(formats, m.Format) {
			formats = append(formats, m.Format)
		}
		for _, t := range m.Tracks {
			mbTracks = append(mbTracks, mbTrack{Track: t, disc: m.Position})
		}
	}
	c.Format = strings.Join(formats, ", ")
	c.TrackCount = len(mbTracks)

	set := func(tag, value string) {
		if value = strings.TrimSpace(value); value != "" {
			c.AlbumTags[tag] = rules.Apply(tag, value)
		}
	}
	set("ALBUM", rel.Title)
	set("ALBUMARTIST", c.Artist)
	set("DATE", rel.Date)
	set("ORIGINALDATE", rel.ReleaseGroup.FirstReleaseDate)
	set("PUBLISHER", c.Label)
	set("MUSICBRAINZ_ALBUMID", rel.ID)
	set("MUSICBRAINZ_RELEASEGROUPID", rel.ReleaseGroup.ID)
	if len(rel.ArtistCredit) == 1 {
		set("MUSICBRAINZ_ALBUMARTISTID", rel.ArtistCredit[0].Artist.ID)
	}
	if rel.Barcode != "" {
		set("BARCODE", rel.Barcode)
	}

	// Tracks: by ISRC first, then by disc and position.
	used := map[int]bool{}
	byISRC := map[string]int{}
	for i, t := range mbTracks {
		for _, isrc := range t.Recording.ISRCs {
			byISRC[strings.ToUpper(isrc)] = i
		}
	}
	trackArtists := map[string]bool{}
	for i, t := range tracks {
		info := t.Info()
		p := MBTrack{File: t.File}
		j, ok := byISRC[strings.ToUpper(strings.TrimSpace(t.Tag("ISRC")))]
		if !ok || used[j] {
			j = slices.IndexFunc(mbTracks, func(m mbTrack) bool { return m.disc == max(info.Disc, 1) && m.Position == info.Number })
			ok = j >= 0 && !used[j]
		}
		if ok {
			used[j] = true
			m := mbTracks[j]
			p.Matched, p.Title, p.Number, p.Disc, p.Recording = true, m.Title, m.Position, m.disc, m.Recording.ID
			if m.Length > 0 && lengths[i] > 0 {
				p.LengthDiff = time.Duration(m.Length)*time.Millisecond - lengths[i]
			}
			trackArtists[musicbrainz.CreditString(m.ArtistCredit)] = true
			c.Matched++
		}
		c.Tracks = append(c.Tracks, p)
	}

	// ARTIST is album-wide in taki, so it is only proposed when MusicBrainz
	// has the same artist on every matched track.
	if len(trackArtists) == 1 {
		for artist := range trackArtists {
			set("ARTIST", artist)
		}
	} else if len(trackArtists) > 1 {
		c.Notes = append(c.Notes, "MusicBrainz credits different artists per track, so Artist is not proposed.")
	}

	c.Genres, c.Genre = a.genreSuggestion(rel, rules)
	return c
}

type mbTrack struct {
	musicbrainz.Track
	disc int
}

// genreSuggestion lists MusicBrainz's genres, most voted first, and picks one:
// the first that the rules or the library already know, else the top one.
func (a *App) genreSuggestion(rel *musicbrainz.Release, rules Rules) ([]string, string) {
	all := append(slices.Clone(rel.ReleaseGroup.Genres), rel.Genres...)
	slices.SortStableFunc(all, func(x, y musicbrainz.Genre) int { return cmp.Compare(y.Count, x.Count) })
	var names []string
	for _, g := range all {
		if !slices.Contains(names, g.Name) {
			names = append(names, g.Name)
		}
	}
	if len(names) == 0 {
		return nil, ""
	}

	var library []string
	if a.collection != nil {
		if genres, err := a.collection.Genres(); err == nil {
			for _, g := range genres {
				library = append(library, g.Name)
			}
		}
	}
	inLibrary := func(name string) string {
		for _, l := range library {
			if collection.Key(l) == collection.Key(name) {
				return l
			}
		}
		return ""
	}
	for _, n := range names {
		v := rules.Apply("GENRE", n)
		if hit := inLibrary(v); hit != "" {
			return names, hit
		}
		if v != n {
			return names, v
		}
	}
	return names, titleCase(names[0])
}

// titleCase capitalises each word: MusicBrainz genres are lower case.
func titleCase(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

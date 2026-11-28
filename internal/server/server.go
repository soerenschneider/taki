// Package server implements the generated api.StrictServerInterface on top of
// internal/app.
package server

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"

	"github.com/soerenschneider/taki/api"
	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/credentials"
)

type Server struct {
	app  *app.App
	base string // the path prefix taki is served under; empty at /
}

var _ api.StrictServerInterface = (*Server)(nil)

func New(a *app.App, basePath string) *Server {
	return &Server{app: a, base: basePath}
}

func (s *Server) ListAlbums(context.Context, api.ListAlbumsRequestObject) (api.ListAlbumsResponseObject, error) {
	albums := s.app.Albums()
	resp := make(api.ListAlbums200JSONResponse, len(albums))
	for i, a := range albums {
		resp[i] = api.Album{Id: a.ID, Dir: a.Dir}
	}
	return resp, nil
}

func (s *Server) DownloadAlbum(ctx context.Context, req api.DownloadAlbumRequestObject) (api.DownloadAlbumResponseObject, error) {
	var opts app.DownloadOptions
	if b := req.Body; b != nil {
		opts.BPM = deref(b.Bpm)
		opts.Genre = deref(b.Genre)
	}

	job, err := s.app.Download(ctx, req.AlbumId, opts)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.DownloadAlbum400JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.DownloadAlbum409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}

	location := s.base + "/jobs/" + job.ID
	return api.DownloadAlbum202JSONResponse{
		Body:    toJob(job),
		Headers: api.DownloadAlbum202ResponseHeaders{Location: &location},
	}, nil
}

func (s *Server) GetAlbumMetadata(ctx context.Context, req api.GetAlbumMetadataRequestObject) (api.GetAlbumMetadataResponseObject, error) {
	tags, err := s.app.AlbumTags(ctx, req.AlbumId)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.GetAlbumMetadata400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.GetAlbumMetadata404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.GetAlbumMetadata409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.GetAlbumMetadata200JSONResponse{AlbumId: req.AlbumId, Tags: tags}, nil
}

func (s *Server) UpdateAlbumMetadata(ctx context.Context, req api.UpdateAlbumMetadataRequestObject) (api.UpdateAlbumMetadataResponseObject, error) {
	var tags map[string]string
	if req.Body != nil {
		tags = req.Body.Tags
	}

	res, err := s.app.UpdateMetadata(ctx, req.AlbumId, tags)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.UpdateAlbumMetadata400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.UpdateAlbumMetadata404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.UpdateAlbumMetadata409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return api.UpdateAlbumMetadata500JSONResponse{Message: err.Error()}, nil
	}
	return api.UpdateAlbumMetadata200JSONResponse{AlbumId: req.AlbumId, Files: res.Files, Tags: res.Tags}, nil
}

func (s *Server) ListJobs(context.Context, api.ListJobsRequestObject) (api.ListJobsResponseObject, error) {
	jobs := s.app.Jobs()
	resp := make(api.ListJobs200JSONResponse, len(jobs))
	for i, j := range jobs {
		resp[i] = toJob(j)
	}
	return resp, nil
}

func (s *Server) GetJob(_ context.Context, req api.GetJobRequestObject) (api.GetJobResponseObject, error) {
	job, err := s.app.Job(req.JobId)
	if app.KindOf(err) == app.NotFound {
		return api.GetJob404JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.GetJob200JSONResponse(toJob(job)), nil
}

func (s *Server) CancelJob(ctx context.Context, req api.CancelJobRequestObject) (api.CancelJobResponseObject, error) {
	err := s.app.CancelJob(ctx, req.JobId)
	switch app.KindOf(err) {
	case app.NotFound:
		return api.CancelJob404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.CancelJob409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.CancelJob204Response{}, nil
}

func toJob(j app.Job) api.Job {
	job := api.Job{
		Id:         j.ID,
		AlbumId:    j.AlbumID,
		Status:     api.JobStatus(j.Status),
		CreatedAt:  j.CreatedAt,
		StartedAt:  j.StartedAt,
		FinishedAt: j.FinishedAt,
		Options: api.DownloadOptions{
			Bpm:   &j.Options.BPM,
			Genre: &j.Options.Genre,
		},
	}
	if j.Status == app.Succeeded {
		job.VerifiedFiles = &j.VerifiedFiles
	}
	if j.Error != "" {
		job.Error = &j.Error
	}
	if j.Done() {
		job.Output = &j.Output
	}
	return job
}

func deref(b *bool) bool {
	return b != nil && *b
}

func (s *Server) ListAlbumTracks(ctx context.Context, req api.ListAlbumTracksRequestObject) (api.ListAlbumTracksResponseObject, error) {
	tracks, err := s.app.Tracks(ctx, req.AlbumId)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.ListAlbumTracks400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.ListAlbumTracks404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.ListAlbumTracks409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	resp := make(api.ListAlbumTracks200JSONResponse, len(tracks))
	for i, t := range tracks {
		info := t.Info()
		resp[i] = api.Track{File: t.File, Title: info.Title, Tags: t.Tags, TrackNumber: nonZero(info.Number), DiscNumber: nonZero(info.Disc)}
	}
	return resp, nil
}

func (s *Server) UpdateTracks(ctx context.Context, req api.UpdateTracksRequestObject) (api.UpdateTracksResponseObject, error) {
	edits := map[string]app.TrackEdit{}
	if req.Body != nil {
		for file, e := range req.Body.Tracks {
			edits[file] = app.TrackEdit{Title: e.Title, Number: e.TrackNumber, Artist: e.Artist}
		}
	}

	res, err := s.app.UpdateTracks(ctx, req.AlbumId, edits)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.UpdateTracks400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.UpdateTracks404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.UpdateTracks409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		msg := err.Error()
		if len(res.Written) > 0 {
			msg += "; tags already written: " + strings.Join(res.Written, ", ")
		}
		return api.UpdateTracks500JSONResponse{Message: msg}, nil
	}
	return api.UpdateTracks200JSONResponse{AlbumId: req.AlbumId, Written: orEmpty(res.Written), Renamed: toRenames(res.Renamed)}, nil
}

func toRenames(rs []app.Rename) []api.Rename {
	out := make([]api.Rename, len(rs))
	for i, r := range rs {
		out[i] = api.Rename{From: r.From, To: r.To}
	}
	return out
}

func (s *Server) ListLibraryGenres(context.Context, api.ListLibraryGenresRequestObject) (api.ListLibraryGenresResponseObject, error) {
	genres, err := s.app.LibraryGenres()
	if app.KindOf(err) == app.Conflict {
		return api.ListLibraryGenres409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	resp := make(api.ListLibraryGenres200JSONResponse, len(genres))
	for i, g := range genres {
		resp[i] = api.LibraryGenre{Name: g.Name, Artists: g.Artists}
		if resp[i].Artists == nil {
			resp[i].Artists = []string{}
		}
	}
	return resp, nil
}

func (s *Server) GetAlbumPlacement(ctx context.Context, req api.GetAlbumPlacementRequestObject) (api.GetAlbumPlacementResponseObject, error) {
	values, err := s.app.SavedValues(ctx, req.AlbumId)
	var p app.Placement
	if err == nil {
		p, err = s.app.Place(values)
	}
	switch app.KindOf(err) {
	case app.Invalid:
		return api.GetAlbumPlacement400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.GetAlbumPlacement404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.GetAlbumPlacement409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}

	resp := api.GetAlbumPlacement200JSONResponse{
		ArtistTag:   api.PlacementArtistTag(p.ArtistTag),
		Problems:    orEmpty(p.Problems),
		Notes:       orEmpty(p.Notes),
		Suggestions: make([]api.Suggestion, len(p.Suggestions)),
		Destination: optional(p.Destination),
		Genre:       optional(p.Genre),
		Artist:      optional(p.Artist),
		Year:        optional(p.Year),
		Album:       optional(p.Album),

		GenreExists:    p.GenreExists,
		ArtistExists:   p.ArtistExists,
		SimilarArtists: orEmpty(p.SimilarArtists),
		ArtistAlbums:   orEmpty(p.ArtistAlbums),
		Renames:        toRenames(p.Renames),
	}
	for i, sg := range p.Suggestions {
		resp.Suggestions[i] = api.Suggestion{Message: sg.Message, Tags: sg.Tags, Alternative: sg.Alternative}
	}
	return resp, nil
}

func (s *Server) MoveAlbumToLibrary(ctx context.Context, req api.MoveAlbumToLibraryRequestObject) (api.MoveAlbumToLibraryResponseObject, error) {
	dest, err := s.app.MoveToLibrary(ctx, req.AlbumId)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.MoveAlbumToLibrary400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.MoveAlbumToLibrary404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.MoveAlbumToLibrary409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return api.MoveAlbumToLibrary500JSONResponse{Message: err.Error()}, nil
	}
	return api.MoveAlbumToLibrary200JSONResponse{AlbumId: req.AlbumId, Destination: dest}, nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonZero(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

func (s *Server) GetArl(context.Context, api.GetArlRequestObject) (api.GetArlResponseObject, error) {
	return api.GetArl200JSONResponse(s.arlStatus(s.app.ARLStatus())), nil
}

func (s *Server) CheckArl(ctx context.Context, _ api.CheckArlRequestObject) (api.CheckArlResponseObject, error) {
	s.app.CheckARLNow(ctx)
	return api.CheckArl200JSONResponse(s.arlStatus(s.app.ARLStatus())), nil
}

// arlStatus adds the latest check to the stored ARL's status.
func (s *Server) arlStatus(st credentials.Status) api.ArlStatus {
	out := toArlStatus(st)
	h := s.app.ARLHealth()
	check := &api.ArlCheck{
		Verdict:       api.ArlCheckVerdict(h.Verdict),
		Message:       optional(h.Message),
		LastError:     optional(h.LastError),
		CheckedAt:     optionalTime(h.CheckedAt),
		LastAttemptAt: optionalTime(h.LastAttemptAt),
		NextCheckAt:   optionalTime(h.NextCheckAt),
	}
	if a := h.Account; a != nil {
		check.Account = &api.DeezerAccount{Id: a.ID, Name: a.Name, Premium: a.Premium}
	}
	out.Check = check
	return out
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func (s *Server) SetArl(ctx context.Context, req api.SetArlRequestObject) (api.SetArlResponseObject, error) {
	if req.Body == nil {
		return api.SetArl400JSONResponse{Message: "request body is required"}, nil
	}
	status, err := s.app.SetARL(ctx, req.Body.Arl)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.SetArl400JSONResponse{Message: err.Error()}, nil
	case app.Rejected:
		return api.SetArl422JSONResponse{Message: err.Error()}, nil
	case app.Upstream:
		return api.SetArl502JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.SetArl200JSONResponse(s.arlStatus(status)), nil
}

func (s *Server) DeleteArl(ctx context.Context, _ api.DeleteArlRequestObject) (api.DeleteArlResponseObject, error) {
	status, err := s.app.DeleteARL(ctx)
	if err != nil {
		return nil, err
	}
	return api.DeleteArl200JSONResponse(s.arlStatus(status)), nil
}

func toArlStatus(st credentials.Status) api.ArlStatus {
	out := api.ArlStatus{
		Configured: st.Source != credentials.None,
		Source:     api.ArlStatusSource(st.Source),
		SavedAt:    st.SavedAt,
	}
	if a := st.Account; a != nil {
		out.Account = &api.DeezerAccount{Id: a.ID, Name: a.Name, Premium: a.Premium}
	}
	return out
}

func (s *Server) ListAlbumCovers(ctx context.Context, req api.ListAlbumCoversRequestObject) (api.ListAlbumCoversResponseObject, error) {
	covers, without, err := s.app.Covers(ctx, req.AlbumId)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.ListAlbumCovers400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.ListAlbumCovers404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.ListAlbumCovers409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	resp := api.ListAlbumCovers200JSONResponse{Covers: make([]api.CoverInfo, len(covers)), TracksWithoutCover: []string{}}
	for i, c := range covers {
		resp.Covers[i] = toCoverInfo(c)
	}
	for _, t := range without {
		resp.TracksWithoutCover = append(resp.TracksWithoutCover, t.File)
	}
	return resp, nil
}

func (s *Server) GetAlbumCover(ctx context.Context, req api.GetAlbumCoverRequestObject) (api.GetAlbumCoverResponseObject, error) {
	mime, data, err := s.app.CoverImage(ctx, req.AlbumId, req.CoverId)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.GetAlbumCover400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.GetAlbumCover404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.GetAlbumCover409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	// The ID is a hash of the image, so a URL always means the same image.
	cache := "private, max-age=31536000, immutable"
	return api.GetAlbumCover200ImageResponse{
		Body:          bytes.NewReader(data),
		ContentType:   mime,
		ContentLength: int64(len(data)),
		Headers:       api.GetAlbumCover200ResponseHeaders{CacheControl: &cache},
	}, nil
}

func (s *Server) SetAlbumCover(ctx context.Context, req api.SetAlbumCoverRequestObject) (api.SetAlbumCoverResponseObject, error) {
	var cover app.Cover
	var err error
	switch {
	case req.JSONBody != nil:
		cover, err = s.app.UseCover(ctx, req.AlbumId, req.JSONBody.CoverId)
	case req.Body != nil:
		var data []byte
		data, err = io.ReadAll(io.LimitReader(req.Body, app.MaxCoverBytes+1))
		if err == nil {
			cover, err = s.app.SetCover(ctx, req.AlbumId, data)
		}
	default:
		return api.SetAlbumCover400JSONResponse{Message: "send an image as application/octet-stream, or a coverId as JSON"}, nil
	}
	switch app.KindOf(err) {
	case app.Invalid:
		return api.SetAlbumCover400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.SetAlbumCover404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.SetAlbumCover409JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return api.SetAlbumCover500JSONResponse{Message: err.Error()}, nil
	}
	return api.SetAlbumCover200JSONResponse(toCoverInfo(cover)), nil
}

func toCoverInfo(c app.Cover) api.CoverInfo {
	info := api.CoverInfo{Id: c.ID, Mime: c.MIME, Width: c.Width, Height: c.Height, Size: c.Size, Tracks: []string{}}
	for _, t := range c.Tracks {
		info.Tracks = append(info.Tracks, t.File)
	}
	return info
}

func (s *Server) LookupMusicBrainz(ctx context.Context, req api.LookupMusicBrainzRequestObject) (api.LookupMusicBrainzResponseObject, error) {
	cands, err := s.app.LookupMusicBrainz(ctx, req.AlbumId)
	switch app.KindOf(err) {
	case app.Invalid:
		return api.LookupMusicBrainz400JSONResponse{Message: err.Error()}, nil
	case app.NotFound:
		return api.LookupMusicBrainz404JSONResponse{Message: err.Error()}, nil
	case app.Conflict:
		return api.LookupMusicBrainz409JSONResponse{Message: err.Error()}, nil
	case app.Upstream:
		return api.LookupMusicBrainz502JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	resp := make(api.LookupMusicBrainz200JSONResponse, len(cands))
	for i, c := range cands {
		out := api.MBCandidate{
			ReleaseId: c.ReleaseID, Url: "https://musicbrainz.org/release/" + c.ReleaseID,
			Title: c.Title, Artist: c.Artist, TrackCount: c.TrackCount,
			MatchedBy: api.MBCandidateMatchedBy(c.MatchedBy), Matched: c.Matched,
			AlbumTags: c.AlbumTags, Genres: orEmpty(c.Genres), Genre: optional(c.Genre), Notes: orEmpty(c.Notes),
			Date: optional(c.Date), Country: optional(c.Country), Label: optional(c.Label),
			Status: optional(c.Status), Type: optional(c.Type), Format: optional(c.Format),
		}
		for _, t := range c.Tracks {
			mt := api.MBTrack{File: t.File, Matched: t.Matched}
			if t.Matched {
				mt.Title, mt.TrackNumber, mt.DiscNumber, mt.RecordingId = &t.Title, nonZero(t.Number), nonZero(t.Disc), optional(t.Recording)
				if t.LengthDiff != 0 {
					secs := float32(t.LengthDiff.Seconds())
					mt.LengthDiffSeconds = &secs
				}
			}
			out.Tracks = append(out.Tracks, mt)
		}
		resp[i] = out
	}
	return resp, nil
}

func (s *Server) GetRules(context.Context, api.GetRulesRequestObject) (api.GetRulesResponseObject, error) {
	return api.GetRules200JSONResponse(toAPIRules(s.app.Rules())), nil
}

func (s *Server) SetRules(ctx context.Context, req api.SetRulesRequestObject) (api.SetRulesResponseObject, error) {
	if req.Body == nil {
		return api.SetRules400JSONResponse{Message: "request body is required"}, nil
	}
	r := app.Rules{NormalizeFeat: req.Body.NormalizeFeat, AutoApply: req.Body.AutoApply}
	for _, a := range req.Body.Genres {
		r.Genres = append(r.Genres, app.Alias{From: a.From, To: a.To})
	}
	for _, a := range req.Body.Artists {
		r.Artists = append(r.Artists, app.Alias{From: a.From, To: a.To})
	}
	err := s.app.SetRules(ctx, r)
	if app.KindOf(err) == app.Invalid {
		return api.SetRules400JSONResponse{Message: err.Error()}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.SetRules200JSONResponse(toAPIRules(s.app.Rules())), nil
}

func toAPIRules(r app.Rules) api.Rules {
	out := api.Rules{Genres: []api.Alias{}, Artists: []api.Alias{}, NormalizeFeat: r.NormalizeFeat, AutoApply: r.AutoApply}
	for _, a := range r.Genres {
		out.Genres = append(out.Genres, api.Alias{From: a.From, To: a.To})
	}
	for _, a := range r.Artists {
		out.Artists = append(out.Artists, api.Alias{From: a.From, To: a.To})
	}
	return out
}

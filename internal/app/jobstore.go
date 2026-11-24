package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/soerenschneider/taki/internal/audit"
)

// keptJobs caps the finished jobs kept across restarts; older ones are
// in the audit log and, for downloads that succeeded, in download.log.
const keptJobs = 200

// interrupted is the error of a job that was running when taki stopped.
const interrupted = "taki stopped while this download was running; download the album again"

// savedJob is a job as kept in the jobs file, with whoever queued it.
type savedJob struct {
	Job
	Actor audit.Actor `json:"actor"`
}

// loadJobs restores the jobs of an earlier run: finished jobs as they
// were, queued ones queued again in their order, and a job that was
// running as failed, since its godeez run ended with taki. A file that
// cannot be read is logged and ignored.
func (a *App) loadJobs() {
	if a.jobsPath == "" {
		return
	}
	data, err := os.ReadFile(a.jobsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var saved []savedJob
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		log.Printf("jobs: ignoring %s: %v", a.jobsPath, err)
		return
	}
	slices.SortFunc(saved, func(x, y savedJob) int { return x.CreatedAt.Compare(y.CreatedAt) })
	now := time.Now().UTC()
	requeued := 0
	// Held while queueing too: run looks a queued job up under a.mu, so it
	// cannot see an ID before its job is in a.jobs.
	a.mu.Lock()
	for _, s := range saved {
		job := s.Job
		job.actor = s.Actor
		switch job.Status {
		case Running:
			job.Status, job.Error, job.FinishedAt = Failed, interrupted, &now
		case Queued:
			select {
			case a.queue <- job.ID:
				requeued++
			default:
				job.Status, job.Error, job.FinishedAt = Failed, interrupted, &now
			}
		}
		a.jobs[job.ID] = &job
	}
	named := a.nameFromAudit()
	a.mu.Unlock()
	if len(saved) > 0 {
		log.Printf("jobs: restored %d, %d queued again", len(saved), requeued)
	}
	if named {
		a.saveJobs()
	}
}

// nameFromAudit gives jobs kept from before they were named their album's
// folder and place in the library, from the audit log, which recorded both
// for every download and move. It reads the log once, and only when a job
// lacks its names; a.mu is held. It reports whether it named any.
func (a *App) nameFromAudit() bool {
	if !slices.ContainsFunc(slices.Collect(maps.Values(a.jobs)), func(j *Job) bool { return j.Title == "" && j.Dir == "" }) {
		return false
	}
	records, _, err := a.audit.Read(audit.Query{Actions: []string{"download.finished", "album.moved"}})
	if err != nil {
		log.Printf("jobs: name from the audit log: %v", err)
		return false
	}
	dirs, moved := map[string]string{}, map[string]string{}
	for _, r := range records { // newest first: keep the newest
		var d struct{ Dir, To string }
		if r.AlbumID == "" || json.Unmarshal(r.Data, &d) != nil {
			continue
		}
		dir := cmp.Or(d.Dir, r.Album)
		if _, ok := dirs[r.AlbumID]; !ok && dir != "" {
			dirs[r.AlbumID] = dir
		}
		if _, ok := moved[r.AlbumID]; !ok && r.Action == "album.moved" && d.To != "" && r.Error == "" {
			moved[r.AlbumID] = d.To
		}
	}
	named := false
	for _, j := range a.jobs {
		if j.Title == "" && j.Dir == "" && dirs[j.AlbumID] != "" {
			j.Dir, named = dirs[j.AlbumID], true
		}
		if j.MovedTo == "" && moved[j.AlbumID] != "" {
			j.MovedTo, named = moved[j.AlbumID], true
		}
	}
	return named
}

// saveJobs writes the jobs file. Call it after changing a job, without
// holding a.mu. Writes are serialised, so the file ends with the latest
// state; failing to write is logged, as the jobs themselves are fine.
func (a *App) saveJobs() {
	if a.jobsPath == "" {
		return
	}
	a.mu.Lock()
	jobs := make([]savedJob, 0, len(a.jobs))
	for _, j := range a.jobs {
		jobs = append(jobs, savedJob{Job: *j, Actor: j.actor})
	}
	a.mu.Unlock()
	slices.SortFunc(jobs, func(x, y savedJob) int { return y.CreatedAt.Compare(x.CreatedAt) })
	// The newest finished jobs, and every unfinished one.
	kept, finished := jobs[:0], 0
	for _, j := range jobs {
		if j.Done() {
			if finished++; finished > keptJobs {
				continue
			}
		}
		kept = append(kept, j)
	}

	data, err := json.MarshalIndent(kept, "", "  ")
	if err != nil {
		log.Printf("jobs: %v", err)
		return
	}
	a.jobsMu.Lock()
	defer a.jobsMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(a.jobsPath), 0o755); err != nil {
		log.Printf("jobs: %v", err)
		return
	}
	tmp := a.jobsPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("jobs: %v", err)
		return
	}
	if err := os.Rename(tmp, a.jobsPath); err != nil {
		_ = os.Remove(tmp)
		log.Printf("jobs: %v", err)
	}
}

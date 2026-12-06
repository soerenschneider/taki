package ui

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/soerenschneider/taki/internal/app"
	"github.com/soerenschneider/taki/internal/collection"
)

// releaseSections are the record types of a discography, in page order.
// Singles and compilations start folded.
var releaseSections = []struct {
	Type, Label string
	Open        bool
}{
	{"album", "Albums", true},
	{"ep", "EPs", true},
	{"single", "Singles", false},
	{"compile", "Compilations", false},
}

type artistView struct {
	Name    string // as the library names the artist
	Enabled bool
	Error   string
	Disco   app.Discography
	// Have and Total count the albums and EPs.
	Have, Total int
	Sections    []releaseSection
	Albums      []albumCard // the library's albums of the artist
}

type releaseSection struct {
	Label    string
	Open     bool
	Releases []app.Release
	Missing  int
}

// libraryArtist shows an artist's library albums and Deezer discography,
// with what is missing to download.
func (u *UI) libraryArtist(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	pick, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	v := artistView{Name: name, Enabled: u.app.DeezerCatalogEnabled()}

	if report, err := u.app.LibraryReport(); err == nil {
		for _, a := range report.Albums {
			if a.Folder != "" && collection.Key(a.Artist) == collection.Key(name) {
				v.Albums = append(v.Albums, cardOf(a))
			}
		}
	}
	if v.Enabled {
		d, err := u.app.ArtistDiscography(r.Context(), name, pick)
		if err != nil {
			v.Error = err.Error()
		}
		v.Disco = d
		for _, s := range releaseSections {
			sec := releaseSection{Label: s.Label, Open: s.Open}
			for _, rel := range d.Releases {
				if rel.RecordType != s.Type {
					continue
				}
				sec.Releases = append(sec.Releases, rel)
				if rel.Status == "missing" {
					sec.Missing++
				}
				if (s.Type == "album" || s.Type == "ep") && rel.Status != "upcoming" {
					v.Total++
					if rel.Status != "missing" {
						v.Have++
					}
				}
			}
			if len(sec.Releases) > 0 {
				v.Sections = append(v.Sections, sec)
			}
		}
	}
	u.render(w, http.StatusOK, "library-artist", v)
}

// artistURL is an artist's page in the library.
func artistURL(name string) string {
	return "/ui/library/artist?" + url.Values{"name": {name}}.Encode()
}

// downloadRelease queues a download from search results, a discography or
// the new releases, with the options saved in the settings, and answers
// with the release's new state. The downloads page refreshes its jobs on
// the "job-queued" event.
func (u *UI) downloadRelease(w http.ResponseWriter, r *http.Request) {
	job, err := u.app.Download(r.Context(), r.FormValue("album"), u.app.DownloadDefaults())
	if err != nil {
		u.fail(w, err, "")
		return
	}
	w.Header().Set("HX-Trigger", "job-queued")
	u.render(w, http.StatusOK, "release-queued", job)
}

// jobs renders the job list, refreshed when a download is queued from
// elsewhere on the page.
func (u *UI) jobs(w http.ResponseWriter, r *http.Request) {
	var jobs []jobView
	for _, j := range u.app.Jobs() {
		jobs = append(jobs, u.jobView(r.Context(), j))
	}
	u.render(w, http.StatusOK, "jobs", jobs)
}

// newReleases renders the new releases section; it polls while a check
// runs.
func (u *UI) newReleases(w http.ResponseWriter, r *http.Request) {
	u.render(w, http.StatusOK, "new-releases", u.app.NewReleases())
}

func (u *UI) checkReleases(w http.ResponseWriter, r *http.Request) {
	if err := u.app.CheckNewReleases(); err != nil {
		u.fail(w, err, "")
		return
	}
	nr := u.app.NewReleases()
	nr.Checking = true // it starts in a moment
	u.render(w, http.StatusOK, "new-releases", nr)
}

func (u *UI) dismissRelease(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("album"), 10, 64)
	if err := u.app.DismissRelease(id); err != nil {
		u.fail(w, err, "")
		return
	}
	u.render(w, http.StatusOK, "new-releases", u.app.NewReleases())
}

// coverOfferView is Deezer's cover for an album, with the request that
// sets it.
type coverOfferView struct {
	Offer      app.CoverOffer
	Post, Path string
	// Target and Swap say where the result goes: the library page's fix
	// area, or a download's cover section.
	Target, Swap string
	Missing      string // why there is no offer
}

func (u *UI) downloadCoverOffer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	offer, err := u.app.DownloadCoverOffer(r.Context(), id)
	v := coverOfferView{Offer: offer, Post: "/ui/albums/" + id + "/deezer-cover", Target: "#cover", Swap: "outerHTML"}
	if err != nil {
		v.Missing = err.Error()
	}
	u.render(w, http.StatusOK, "deezer-cover-offer", v)
}

func (u *UI) useDownloadCoverOffer(w http.ResponseWriter, r *http.Request) {
	album, err := u.app.Album(r.PathValue("id"))
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	c, err := u.app.UseDownloadCoverOffer(r.Context(), album.ID)
	if err != nil {
		u.fail(w, err, "#cover-error")
		return
	}
	u.coverChanged(w, r, album, c)
}

func (u *UI) libraryCoverOffer(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	offer, err := u.app.LibraryCoverOffer(r.Context(), p)
	v := coverOfferView{Offer: offer, Post: "/ui/library/deezer-cover", Path: p, Target: "#library-fix", Swap: "innerHTML"}
	if err != nil {
		v.Missing = err.Error()
	}
	u.render(w, http.StatusOK, "deezer-cover-offer", v)
}

func (u *UI) useLibraryCoverOffer(w http.ResponseWriter, r *http.Request) {
	c, err := u.app.UseLibraryCoverOffer(r.Context(), r.FormValue("path"))
	u.libraryCoverSet(w, c, err)
}

// ignoredView is the settings' list of ignored releases.
type ignoredView struct {
	// Shown while new release checks are on, or something is ignored.
	Shown    bool
	Releases []app.IgnoredRelease
	Message  string
}

func (u *UI) ignoredView(msg string) ignoredView {
	v := ignoredView{Releases: u.app.IgnoredReleases(), Message: msg}
	v.Shown = len(v.Releases) > 0 || u.app.NewReleases().Enabled || msg != ""
	return v
}

// restoreRelease stops ignoring a release.
func (u *UI) restoreRelease(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("album"), 10, 64)
	if err := u.app.RestoreRelease(id); err != nil {
		u.fail(w, err, "#ignored-error")
		return
	}
	u.render(w, http.StatusOK, "ignored-releases", u.ignoredView("Shown again among the new releases while it is new."))
}

package crossseed

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/qbit"
	"github.com/V3x0rV3x/D3X/internal/torrent"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

func scanSameVideo(t *testing.T, copies [][]byte, fiche []byte) (*Engine, map[string]string) {
	t.Helper()
	isolatedConfig(t)
	pf, _ := torrent.Parse(fiche)
	inFiche := map[int64]bool{}
	for _, f := range pf.Files {
		inFiche[f.Size] = true
	}
	fq := &fakeQbit{list: map[string]*fakeTorrent{}, complete: map[string]float64{}}
	hashes := map[string]string{}
	for _, raw := range copies {
		p, _ := torrent.Parse(raw)
		h := strings.ToLower(p.InfoHash)
		hashes[p.Name] = h
		fq.list[h] = &fakeTorrent{Torrent: qbit.Torrent{
			Hash: h, Name: p.Name, SavePath: "/data", ContentPath: "/data/" + p.Name, Progress: 1, State: "stalledUP",
			Size: p.Total, TotalSize: p.Total, MagnetURI: "magnet:?xt=urn:btih:" + h + "&tr=https%3A%2F%2Fautre.invalid%2Fannounce",
		}, raw: raw}
	}
	qs := httptest.NewServer(fq.handler(t))
	t.Cleanup(qs.Close)
	vs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			io.WriteString(w, `{"username":"test","ratio":2.5,"hitAndRun":0}`)
		case "/api/d3x/match":
			io.WriteString(w, `{"results":[]}`)
		case "/api/d3x/match-files":
			var in struct{ Sizes []int64 }
			json.NewDecoder(r.Body).Decode(&in)
			out := map[string][]v3x.FileMatch{}
			for _, s := range in.Sizes {
				if inFiche[s] {
					out[fmt.Sprint(s)] = []v3x.FileMatch{{ID: "55555555-5555-4555-8555-555555555555", Name: pf.Name, InfoHash: pf.InfoHash, Size: pf.Total, FileCount: len(pf.Files), Seeders: 3}}
				}
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"matches": out})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(vs.Close)
	q, _ := client.New(client.Options{URL: qs.URL, User: "admin", Pass: "secret"})
	e := New(oneClient(q, v3x.New(vs.URL, "cle", "D3X/test"), config.Defaults()))
	if err := e.StartScan(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !e.Scanning() })
	return e, hashes
}

func rowNamed(t *testing.T, e *Engine, name string) Row {
	t.Helper()
	for _, r := range e.Rows() {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("ligne absente : %s", name)
	return Row{}
}

const otherTracker = "https://autre.invalid/announce"

// Une saison dont seule l'intégrale est sur V3X : la fiche contient bien plus
// que la copie, elle ne lui est pas rapprochée. L'intégrale, elle, l'est.
func TestSameVideoSeasonNotIntegrale(t *testing.T) {
	integ := map[string]int64{}
	season := map[string]int64{}
	for i := 1; i <= 10; i++ {
		size := int64(300_000_000 + i*1_000_000)
		integ[fmt.Sprintf("Serie.INTEGRALE.MULTi.1080p-FW/Serie.S%02dE01.mkv", i)] = size
		if i == 3 {
			season["Serie.S03.MULTi.1080p-FW/Serie.S03E01.mkv"] = size
		}
	}
	files := map[string]int64{}
	for p, s := range integ {
		files[strings.Replace(p, "-FW", "-GRP", 1)] = s
	}
	onV3X := mkTorrent("Serie.INTEGRALE.MULTi.1080p-GRP", files, "https://announce.v3x.club/pk/announce", "")
	e, _ := scanSameVideo(t, [][]byte{
		mkTorrent("Serie.INTEGRALE.MULTi.1080p-FW", integ, otherTracker, "AUTRE"),
		mkTorrent("Serie.S03.MULTi.1080p-FW", season, otherTracker, "AUTRE"),
	}, onV3X)
	if r := rowNamed(t, e, "Serie.INTEGRALE.MULTi.1080p-FW"); r.Status != StSameVideo || r.Match == nil {
		t.Fatalf("intégrale : %s (%s)", r.Status, r.Detail)
	}
	if r := rowNamed(t, e, "Serie.S03.MULTi.1080p-FW"); r.Status != StNone || r.Match != nil {
		t.Fatalf("saison : %s (%s), attendu %s", r.Status, r.Detail, StNone)
	}
}

// Une copie plus grande que la fiche (un pack, la fiche est un épisode) reste
// rapprochée.
func TestSameVideoPackBiggerThanFiche(t *testing.T) {
	pack := mkTorrent("Serie.S01.MULTi.1080p-FW", map[string]int64{
		"Serie.S01.MULTi.1080p-FW/Serie.S01E01.mkv": 300_000_000,
		"Serie.S01.MULTi.1080p-FW/Serie.S01E02.mkv": 290_000_000,
		"Serie.S01.MULTi.1080p-FW/Serie.S01E03.mkv": 280_000_000,
	}, otherTracker, "AUTRE")
	ep := mkTorrent("Serie.S01E01.MULTi.1080p-GRP", map[string]int64{"Serie.S01E01.MULTi.1080p-GRP.mkv": 300_000_000}, "https://announce.v3x.club/pk/announce", "")
	e, _ := scanSameVideo(t, [][]byte{pack}, ep)
	if r := rowNamed(t, e, "Serie.S01.MULTi.1080p-FW"); r.Status != StSameVideo || r.Match == nil || r.Match.Kind != "same_video" {
		t.Fatalf("pack : %s (%s)", r.Status, r.Detail)
	}
}

// Un ajout suivi en échec sur la copie A : la copie B, rapprochée de la même
// fiche, n'en affiche ni le statut ni le détail.
func TestWatchOnlyOwnRow(t *testing.T) {
	a := mkTorrent("Film.2004.MULTi.VFF.1080p-FW", map[string]int64{"Film.2004.MULTi.VFF.1080p-FW.mkv": 300_000_000}, otherTracker, "AUTRE")
	b := mkTorrent("Film.2004.MULTi.VFI.1080p-FW", map[string]int64{"Film.2004.MULTi.VFI.1080p-FW/Film.mkv": 300_000_000, "Film.2004.MULTi.VFI.1080p-FW/a.nfo": 1234}, otherTracker, "AUTRE")
	fiche := mkTorrent("Film.2004.MULTi.1080p-GRP", map[string]int64{"Film.2004.MULTi.1080p-GRP/Film.mkv": 300_000_000, "Film.2004.MULTi.1080p-GRP/Film.nfo": 7393}, "https://announce.v3x.club/pk/announce", "")
	e, _ := scanSameVideo(t, [][]byte{a, b}, fiche)
	ra := rowNamed(t, e, "Film.2004.MULTi.VFF.1080p-FW")
	e.mu.Lock()
	other := *e.rows[ra.Key]
	other.Key, other.Name, other.Alts = "autre-ligne", "Film.2004.MULTi.VFI.1080p-FW", nil
	e.rows[other.Key] = &other
	e.mu.Unlock()
	rb := rowNamed(t, e, "Film.2004.MULTi.VFI.1080p-FW")
	if ra.Match == nil || rb.Match == nil || ra.Match.InfoHash != rb.Match.InfoHash {
		t.Fatalf("les deux copies doivent viser la même fiche : %+v / %+v", ra.Match, rb.Match)
	}
	e.Watch("", ra.Key, ra.Name, ra.Match.ID, ra.Match.InfoHash)
	e.mu.Lock()
	w := e.watches[strings.ToLower(ra.Match.InfoHash)]
	w.Status, w.Detail = StFailed, "vérification échouée"
	e.mu.Unlock()
	if r := rowNamed(t, e, ra.Name); r.Status != StFailed || r.Detail != "vérification échouée" {
		t.Fatalf("copie A : %s (%s)", r.Status, r.Detail)
	}
	if r := rowNamed(t, e, rb.Name); r.Status != StSameVideo || r.Detail == "vérification échouée" {
		t.Fatalf("copie B : %s (%s)", r.Status, r.Detail)
	}
}

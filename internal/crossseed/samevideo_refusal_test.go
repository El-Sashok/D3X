package crossseed

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/qbit"
	"github.com/V3x0rV3x/D3X/internal/torrent"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

// refusedRow : une ligne « Même vidéo » dont l'ajout est demandé, la ligne
// telle qu'elle est une fois l'ajout refusé. occupant : un autre torrent du
// client, ajouté avant l'analyse.
func refusedRow(t *testing.T, local, onV3X []byte, video int64, disk map[string]int64, occupant []byte) (*Engine, Row) {
	t.Helper()
	e, _ := sameVideoEnv(t, [][]byte{local, occupant}, onV3X, []int64{video}, disk)
	pl, _ := torrent.Parse(local)
	var key string
	for _, r := range e.Rows() {
		if r.Name == pl.Name {
			if r.Status != StSameVideo || !r.CanAdd {
				t.Fatalf("avant l'ajout : %s (%s), canAdd %v", r.Status, r.Detail, r.CanAdd)
			}
			key = r.Key
		}
	}
	if key == "" {
		t.Fatal("ligne absente")
	}
	if n, err := e.Apply([]string{key}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var got Row
	waitFor(t, func() bool {
		for _, r := range e.Rows() {
			if r.Key == key && r.Status != StQueued && !(r.Status == StSameVideo && r.Detail == "") {
				got = r
				return true
			}
		}
		return false
	})
	return e, got
}

// sameVideoEnv : un client avec les torrents locaux, un V3X qui donne onV3X
// pour les tailles de vidéo sizes, et l'analyse faite.
func sameVideoEnv(t *testing.T, locals [][]byte, onV3X []byte, sizes []int64, disk map[string]int64) (*Engine, *fakeQbit) {
	t.Helper()
	return sameVideoEnvIn(t, locals, nil, onV3X, sizes, disk)
}

// sameVideoEnvIn : comme sameVideoEnv, chaque copie rangée dans le dossier de
// même rang de dirs (« /data/autre » par défaut).
func sameVideoEnvIn(t *testing.T, locals [][]byte, dirs []string, onV3X []byte, sizes []int64, disk map[string]int64) (*Engine, *fakeQbit) {
	t.Helper()
	isolatedConfig(t)
	const id = "66666666-6666-4666-8666-666666666666"
	fq := &fakeQbit{list: map[string]*fakeTorrent{}, complete: map[string]float64{}, disk: disk}
	for i, raw := range locals {
		if raw == nil {
			continue
		}
		dir := "/data/autre"
		if i < len(dirs) {
			dir = dirs[i]
		}
		p, _ := torrent.Parse(raw)
		h := strings.ToLower(p.InfoHash)
		fq.list[h] = &fakeTorrent{Torrent: qbit.Torrent{
			Hash: h, Name: p.Name, SavePath: dir, ContentPath: dir + "/" + p.Name, Progress: 1, State: "stalledUP",
			Size: p.Total, TotalSize: p.Total, MagnetURI: "magnet:?xt=urn:btih:" + h + "&tr=https%3A%2F%2Fautre.invalid%2Fannounce",
		}, raw: raw}
	}
	pv, _ := torrent.Parse(onV3X)
	bySize := map[string][]v3x.FileMatch{}
	for _, s := range sizes {
		bySize[strconv.FormatInt(s, 10)] = []v3x.FileMatch{{ID: id, Name: pv.Name, InfoHash: pv.InfoHash, Size: pv.Total, FileCount: len(pv.Files), Seeders: 26}}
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
			json.NewEncoder(w).Encode(map[string]interface{}{"matches": bySize})
		case "/torznab/download":
			w.Write(onV3X)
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
	return e, fq
}

func requireFinal(t *testing.T, e *Engine, r Row, reason string) {
	t.Helper()
	if r.Status != StSameVideoNo || !strings.Contains(r.Detail, reason) {
		t.Fatalf("%s : %q, attendu « Pose impossible » avec %q", r.Status, r.Detail, reason)
	}
	if statusLabel[StSameVideoNo] != "Pose impossible" {
		t.Fatalf("libellé : %q", statusLabel[StSameVideoNo])
	}
	if statusGroup[r.Status] != 4 {
		t.Fatalf("groupe %d, attendu 4 (Autres)", statusGroup[r.Status])
	}
	if r.CanAdd {
		t.Fatal("la ligne reste ajoutable")
	}
	if n, err := e.Apply([]string{r.Key}); err != nil || n != 0 {
		t.Fatalf("Apply : %d %v, rien ne doit être mis en file", n, err)
	}
}

func TestSameVideoFinalRefusalLeavesAddTab(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Film.A", map[string]int64{"Film.A.mkv": 300_000_000, "Film.A.nfo": 90}, tr, "AUTRE")
	onV3X := mkTorrent("Film.A", map[string]int64{"Film.A.mkv": 299_000_000, "Film.A.nfo": 4_510}, v3xTr, "")
	e, r := refusedRow(t, local, onV3X, 300_000_000, map[string]int64{"/data/autre/Film.A/Film.A.mkv": 300_000_000}, nil)
	requireFinal(t, e, r, "n'a pas d'équivalent de même taille")
}

func TestSameVideoMissingFilesFinal(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Film.B", map[string]int64{"Film.B.mkv": 340_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Film.B", map[string]int64{"Film.B.mkv": 340_000_000, "Sample/sample.mkv": 50_000_000}, v3xTr, "")
	e, r := refusedRow(t, local, onV3X, 340_000_000, map[string]int64{"/data/autre/Film.B/Film.B.mkv": 340_000_000}, nil)
	requireFinal(t, e, r, "pas seulement de petites annexes")
}

func TestSameVideoOccupiedRetryable(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Ma.Copie", map[string]int64{"copie.mkv": 320_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Film.Z", map[string]int64{"Film.Z.mkv": 320_000_000}, v3xTr, "")
	occupant := mkTorrent("Film.Z", map[string]int64{"autre.mkv": 7_000_000}, tr, "AUTRE")
	e, r := refusedRow(t, local, onV3X, 320_000_000, map[string]int64{"/data/autre/Ma.Copie/copie.mkv": 320_000_000}, occupant)
	if r.Status != StSameVideo || !r.CanAdd || !r.Refused || !strings.Contains(r.Detail, "est déjà l'emplacement d'un autre torrent") {
		t.Fatalf("%s : %q, canAdd %v, refused %v", r.Status, r.Detail, r.CanAdd, r.Refused)
	}
	if n, err := e.Apply([]string{r.Key}); err != nil || n != 1 {
		t.Fatalf("réessayer : %d %v", n, err)
	}
}

func TestFinalRefusalIsTyped(t *testing.T) {
	if !isFinal(&finalError{Reason: "x"}) || isFinal(errors.New("x")) || isFinal(&LinkError{Reason: "x"}) {
		t.Fatal("isFinal")
	}
}

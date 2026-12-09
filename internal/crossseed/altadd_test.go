package crossseed

import (
	"encoding/json"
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

// Une release identique seedée en deux endroits : si la première copie a
// disparu du disque, l'ajout passe à la suivante au lieu de s'arrêter.
func TestAddIdenticalTriesAlts(t *testing.T) {
	isolatedConfig(t)
	files := map[string]int64{"P.mkv": 2_000_000_000}
	copyA := mkTorrent("Release.P", files, "https://un.invalid/announce", "UN")
	copyB := mkTorrent("Release.P", files, "https://deux.invalid/announce", "DEUX")
	onV3X := mkTorrent("Release.P", files, "https://announce.v3x.club/pk/announce", "")
	pv, _ := torrent.Parse(onV3X)

	fq := &fakeQbit{list: map[string]*fakeTorrent{}, complete: map[string]float64{},
		disk: map[string]int64{"/data/a/Autre.mkv": 1, "/data/b/Autre.mkv": 1}}
	for i, raw := range [][]byte{copyA, copyB} {
		p, _ := torrent.Parse(raw)
		h := strings.ToLower(p.InfoHash)
		dir := []string{"/data/a", "/data/b"}[i]
		fq.list[h] = &fakeTorrent{Torrent: qbit.Torrent{
			Hash: h, Name: p.Name, SavePath: dir, ContentPath: dir + "/" + p.Name, Progress: 1, State: "stalledUP",
			Size: p.Total, TotalSize: p.Total, MagnetURI: "magnet:?xt=urn:btih:" + h + "&tr=https%3A%2F%2Fun.invalid%2Fannounce",
		}, raw: raw}
	}
	qs := httptest.NewServer(fq.handler(t))
	defer qs.Close()
	vs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			io.WriteString(w, `{"username":"test","ratio":2.5,"hitAndRun":0}`)
		case "/api/d3x/match":
			var in struct{ Items []v3x.MatchItem }
			json.NewDecoder(r.Body).Decode(&in)
			type res struct {
				Key   string     `json:"key"`
				Match *v3x.Match `json:"match"`
			}
			var out []res
			for _, it := range in.Items {
				out = append(out, res{Key: it.Key, Match: &v3x.Match{Kind: "exact", ID: "44444444-4444-4444-4444-444444444444", Name: "Release.P", InfoHash: pv.InfoHash, Seeders: 3, Size: pv.Total}})
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"results": out})
		case "/torznab/download":
			w.Write(onV3X)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer vs.Close()

	q, _ := client.New(client.Options{URL: qs.URL, User: "admin", Pass: "secret"})
	e := New(oneClient(q, v3x.New(vs.URL, "cle", "D3X/test"), config.Defaults()))
	if err := e.StartScan(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !e.Scanning() })
	var key, alt string
	e.mu.Lock()
	for _, r := range e.rows {
		if r.Name == "Release.P" && r.Status == StAdd && len(r.Alts) == 1 {
			key, alt = r.Key, r.Alts[0].contentPath
		}
	}
	e.mu.Unlock()
	if key == "" {
		t.Fatalf("une ligne à ajouter avec une copie de secours : %+v", e.Rows())
	}
	fq.mu.Lock()
	fq.disk[alt+"/P.mkv"] = 2_000_000_000
	fq.mu.Unlock()
	if _, err := e.Apply([]string{key}); err != nil {
		t.Fatal(err)
	}
	h := strings.ToLower(pv.InfoHash)
	waitFor(t, func() bool { st, ok := e.WatchOf(h); return ok && st.Status == StSeeding })
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if ft := fq.list[h]; ft == nil || ft.SavePath+"/"+pv.Name != alt {
		t.Fatalf("ajout : %+v, attendu sur %s", ft, alt)
	}
}

package crossseed

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/torrent"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

func fichePass(rs ...*Row) (map[string]*Row, []string) {
	rows := map[string]*Row{}
	var order []string
	for _, r := range rs {
		rows[r.Key] = r
		order = append(order, r.Key)
	}
	return rows, order
}

func ficheRow(key, status, kind string, copies int) *Row {
	return &Row{Key: key, Name: key, Copies: copies, Status: status, CanAdd: true, Client: "c", Path: "/data/" + key,
		Match: &v3x.Match{ID: "fiche-1", Kind: kind}}
}

func TestOneRowPerFicheAcrossTabs(t *testing.T) {
	season := ficheRow("Serie.S01.copie", StRenamed, "renamed", 1)
	full := ficheRow("Serie.Integrale", StSameVideo, "same_video", 2)
	rows, order := fichePass(full, season)
	oneRowPerFiche(order, rows, rows)
	if len(rows) != 1 || rows[season.Key] == nil {
		t.Fatalf("lignes : %v", rows)
	}
	got := rows[season.Key]
	if got.Status != StRenamed || got.Copies != 3 {
		t.Fatalf("statut %q, copies %d", got.Status, got.Copies)
	}
	if len(got.Alts) != 1 || got.Alts[0].Path != "/data/Serie.Integrale" || got.Alts[0].match.Kind != "same_video" {
		t.Fatalf("copies de secours : %+v", got.Alts)
	}
	for _, r := range rows {
		if r.Status == StSameVideo {
			t.Fatal("aucune ligne « Même vidéo » ne doit rester")
		}
	}
}

func TestOneRowPerFicheIdenticalWins(t *testing.T) {
	same := ficheRow("Serie.Integrale", StSameVideo, "same_video", 1)
	ident := ficheRow("Serie.S01", StAdd, "exact", 1)
	rows, order := fichePass(same, ident)
	oneRowPerFiche(order, rows, rows)
	if len(rows) != 1 || rows[ident.Key] == nil || rows[ident.Key].Status != StAdd {
		t.Fatalf("lignes : %v", rows)
	}
	if len(rows[ident.Key].Alts) != 1 {
		t.Fatalf("copies de secours : %+v", rows[ident.Key].Alts)
	}
}

func TestOneRowPerFicheKeepsAddable(t *testing.T) {
	season := ficheRow("Serie.S01.copie", StRenamed, "renamed", 1)
	season.CanAdd = false
	full := ficheRow("Serie.Integrale", StSameVideo, "same_video", 1)
	rows, order := fichePass(season, full)
	oneRowPerFiche(order, rows, rows)
	if len(rows) != 1 || rows[full.Key] == nil || !rows[full.Key].CanAdd {
		t.Fatalf("lignes : %v", rows)
	}
	if got := rows[full.Key]; got.Copies != 2 || len(got.Alts) != 1 || got.Alts[0].Path != "/data/"+season.Key {
		t.Fatalf("copies %d, de secours : %+v", got.Copies, got.Alts)
	}
}

func TestOneRowPerFicheRankBeatsFirstOf(t *testing.T) {
	isolatedConfig(t)
	files := map[string]int64{"P.mkv": 2_000_000_000}
	onV3X := mkTorrent("Release.P", files, "https://announce.v3x.club/pk/announce", "")
	pv, _ := torrent.Parse(onV3X)
	renamedCopy := mkTorrent("Release.P", map[string]int64{"p.autre.mkv": 2_000_000_000}, "https://un.invalid/announce", "UN")
	sameCopy := mkTorrent("Release.P", files, "https://deux.invalid/announce", "DEUX")
	fq := &fakeQbit{list: map[string]*fakeTorrent{}, complete: map[string]float64{}}
	fq.seed(renamedCopy, "/data/a", "un.invalid")
	fq.seed(sameCopy, "/data/b", "deux.invalid")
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
				kind := "renamed"
				if it.ContentHash == pv.ContentHash {
					kind = "exact"
				}
				out = append(out, res{Key: it.Key, Match: &v3x.Match{Kind: kind, ID: "44444444-4444-4444-4444-444444444444", Name: "Release.P", InfoHash: pv.InfoHash, Seeders: 3, Size: pv.Total}})
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"results": out})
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
	rows := e.Rows()
	if len(rows) != 1 || rows[0].Status != StAdd || rows[0].Copies != 2 || len(rows[0].Alts) != 1 || rows[0].Alts[0].Path != "/data/a/Release.P" {
		t.Fatalf("lignes : %+v", rows)
	}
}

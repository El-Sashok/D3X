package crossseed

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/journal"
	"github.com/V3x0rV3x/D3X/internal/torrent"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

func offline() Clients {
	return func() (*Env, error) { return nil, errors.New("hors ligne") }
}

func ownEvent(id, hash, content string, active bool) journal.Event {
	detail := journal.DetailPending
	if active {
		detail = journal.DetailActive
	}
	return journal.Event{Kind: "published", Name: "Film.Fictif." + id, InfoHash: hash, ID: id, Detail: detail, Client: "c1", Content: content, Sizes: "t" + content, Total: 5000}
}

func putRow(e *Engine, key, content, path string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rows[key] = &Row{Key: key, Name: key, Status: StNone, Client: "c1", Path: path, contentPath: path, sig: &Sig{ContentHash: content, SizeHash: "t" + content, Total: 5000}}
}

func ownRow(t *testing.T, e *Engine, key string) Row {
	t.Helper()
	for _, r := range e.Rows() {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("ligne %q absente", key)
	return Row{}
}

// Une release que D3X vient de publier reste dans « Pas sur V3X » mais n'est
// plus publiable : son état suit la vérification du client, et le serveur
// refuse de la renvoyer. Le contenu est reconnu à l'endroit du torrent publié
// dans le même client, sinon à l'empreinte de ses fichiers.
func TestOwnPublicationRowState(t *testing.T) {
	isolatedConfig(t)
	e := New(offline())
	hash := strings.Repeat("a", 40)
	e.TrackPublished(ownEvent("fiche-1", hash, "ch1", false))
	putRow(e, "chemin", "autre-contenu", "/data/Film.Fictif")
	putRow(e, "empreinte", "ch1", "/liens/Film.Fictif")
	putRow(e, "ailleurs", "autre-contenu", "/data/Autre.Fictif")
	e.mu.Lock()
	e.rows["autre-client"] = &Row{Key: "autre-client", Status: StNone, Client: "c2", Path: "/data/Film.Fictif", contentPath: "/data/Film.Fictif", sig: &Sig{ContentHash: "autre-contenu"}}
	e.mu.Unlock()
	e.noteOwnPaths([]Listed{{Target: Target{ID: "c1"}, List: []client.Torrent{{Hash: hash, ContentPath: "/data/Film.Fictif"}}}})

	e.Watch("c1", "pub:j1", "Film.Fictif.fiche-1", "fiche-1", hash)
	e.mu.Lock()
	e.watches[hash].Progress = 0.42
	e.mu.Unlock()

	for _, k := range []string{"chemin", "empreinte"} {
		r := ownRow(t, e, k)
		if r.Status != StNone || r.Own == nil {
			t.Fatalf("%s : %+v, attendu « Pas sur V3X » avec sa publication", k, r)
		}
		if r.Own.State != "checking" || r.Own.Progress != 0.42 || r.Own.URL != v3x.TorrentURL("fiche-1") {
			t.Fatalf("%s : publication %+v", k, r.Own)
		}
	}
	for _, k := range []string{"ailleurs", "autre-client"} {
		if r := ownRow(t, e, k); r.Own != nil {
			t.Fatalf("%s associée à tort : %+v", k, r.Own)
		}
	}

	if id, ok := e.OwnPublication(Sig{ContentHash: "ch1", SizeHash: "tch1", Total: 5000}); !ok || id != "fiche-1" {
		t.Fatalf("publication refusée côté serveur attendue, reçu %q %v", id, ok)
	}
	if _, ok := e.OwnPublication(Sig{ContentHash: "autre-contenu", SizeHash: "tautre-contenu", Total: 5000}); ok {
		t.Fatal("un autre contenu ne doit pas être refusé")
	}

	e.mu.Lock()
	delete(e.watches, hash)
	e.mu.Unlock()
	if r := ownRow(t, e, "chemin"); r.Own.State != "pending" {
		t.Fatalf("envoi en attente, client fini : état %q, attendu pending", r.Own.State)
	}
}

// Envoi accepté en ligne : dès que le client a vérifié à 100 %, la ligne passe
// dans « Déjà en seed pour V3X » sans nouvelle analyse.
func TestOwnPublicationActiveMovesToSeeding(t *testing.T) {
	isolatedConfig(t)
	pub := mkTorrent("Release.P", map[string]int64{"P.mkv": 1_000_000_000}, "https://announce.v3x.club/pk/announce", "")
	pp, _ := torrent.Parse(pub)
	hp := strings.ToLower(pp.InfoHash)
	fq := &fakeQbit{list: map[string]*fakeTorrent{}, complete: map[string]float64{hp: 1}}
	qs := httptest.NewServer(fq.handler(t))
	defer qs.Close()
	vs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/me" {
			io.WriteString(w, `{"username":"test","ratio":2.5,"hitAndRun":0}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer vs.Close()
	q, _ := client.New(client.Options{URL: qs.URL, User: "admin", Pass: "secret"})
	clients := oneClient(q, v3x.New(vs.URL, "cle", "D3X/test"), config.Defaults())
	e := New(clients)
	env, err := clients()
	if err != nil {
		t.Fatal(err)
	}

	ev := ownEvent("fiche-2", hp, pp.ContentHash, true)
	ev.Sizes, ev.Total = pp.SizeHash, pp.Total
	e.TrackPublished(ev)
	putRow(e, "copie", pp.ContentHash, "/liens/Release.P")
	e.HoldPublished(time.Minute)
	if _, err := e.AddAndVerify(t.Context(), env.Targets[0], env.Cfg, "pub:1", "fiche-2", pub, "/data"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		st, _ := e.WatchOf(hp)
		return st.Status == StChecking && st.Detail == HeldDetail
	})
	if r := ownRow(t, e, "copie"); r.Status != StNone || r.Own == nil || r.Own.State != "checking" {
		t.Fatalf("pendant la vérification : %+v", r)
	}

	e.HoldPublished(0)
	waitFor(t, func() bool { return ownRow(t, e, "copie").Status == StOnV3X })
	r := ownRow(t, e, "copie")
	if r.Own != nil || r.Match == nil || r.Match.ID != "fiche-2" {
		t.Fatalf("après la vérification : %+v", r)
	}
	if e.State().Scan.Phase != "idle" {
		t.Fatalf("aucune analyse ne devait tourner : %q", e.State().Scan.Phase)
	}
	if _, ok := e.OwnPublication(Sig{ContentHash: pp.ContentHash, SizeHash: pp.SizeHash, Total: pp.Total}); ok {
		t.Fatal("la publication ne doit plus être suivie")
	}
}

type pollSite struct {
	mu    sync.Mutex
	calls [][]string
	valid map[string]string // clé → info-hash de la fiche validée
}

func (p *pollSite) handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/d3x/match" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var in struct{ Items []v3x.MatchItem }
	json.NewDecoder(r.Body).Decode(&in)
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []string
	var out []map[string]interface{}
	for _, it := range in.Items {
		keys = append(keys, it.Key)
		var m interface{}
		if h, ok := p.valid[it.Key]; ok {
			m = map[string]interface{}{"kind": "self", "id": it.Key, "name": "Film", "infoHash": h}
		}
		out = append(out, map[string]interface{}{"key": it.Key, "match": m})
	}
	p.calls = append(p.calls, keys)
	json.NewEncoder(w).Encode(map[string]interface{}{"results": out})
}

func (p *pollSite) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// Envoi en attente de validation : un seul appel V3X pour toutes les
// publications en attente, au plus toutes les 10 minutes, et plus aucun
// quand il n'en reste pas. Une fiche validée fait basculer sa ligne.
func TestOwnPublicationPendingPoll(t *testing.T) {
	isolatedConfig(t)
	site := &pollSite{valid: map[string]string{}}
	vs := httptest.NewServer(http.HandlerFunc(site.handler))
	defer vs.Close()
	fq := &fakeQbit{list: map[string]*fakeTorrent{}}
	qs := httptest.NewServer(fq.handler(t))
	defer qs.Close()
	q, _ := client.New(client.Options{URL: qs.URL, User: "admin", Pass: "secret"})
	e := New(oneClient(q, v3x.New(vs.URL, "cle", "D3X/test"), config.Defaults()))

	hashes := map[string]string{}
	for _, id := range []string{"fiche-a", "fiche-b", "fiche-c"} {
		hashes[id] = strings.Repeat(string(id[len(id)-1]), 40)
		e.TrackPublished(ownEvent(id, hashes[id], "ch-"+id, false))
		putRow(e, "ligne-"+id, "ch-"+id, "/data/"+id)
	}
	t0 := time.Now()
	e.pollOwn(t0.Add(time.Minute))
	if site.count() != 0 {
		t.Fatal("aucun appel avant 10 minutes")
	}
	e.pollOwn(t0.Add(ownEvery + time.Minute))
	if site.count() != 1 || len(site.calls[0]) != 3 {
		t.Fatalf("un seul appel pour les trois publications attendu : %v", site.calls)
	}
	e.pollOwn(t0.Add(ownEvery + 5*time.Minute))
	if site.count() != 1 {
		t.Fatal("pas plus d'un appel toutes les 10 minutes")
	}
	if r := ownRow(t, e, "ligne-fiche-b"); r.Status != StNone || r.Own == nil {
		t.Fatalf("fiche encore en attente : %+v", r)
	}

	site.mu.Lock()
	site.valid["fiche-b"] = hashes["fiche-b"]
	site.mu.Unlock()
	e.pollOwn(t0.Add(2*ownEvery + 2*time.Minute))
	if site.count() != 2 || len(site.calls[1]) != 3 {
		t.Fatalf("deuxième appel : %v", site.calls)
	}
	if r := ownRow(t, e, "ligne-fiche-b"); r.Status != StOnV3X || r.Own != nil {
		t.Fatalf("fiche validée : %+v", r)
	}
	for _, id := range []string{"fiche-a", "fiche-c"} {
		if r := ownRow(t, e, "ligne-"+id); r.Status != StNone || r.Own == nil || r.Own.State != "pending" {
			t.Fatalf("%s doit rester en attente : %+v", id, r)
		}
	}

	e.pollOwn(t0.Add(3*ownEvery + 3*time.Minute))
	if site.count() != 3 || len(site.calls[2]) != 2 {
		t.Fatalf("troisième appel sans la fiche validée : %v", site.calls)
	}
	site.mu.Lock()
	site.valid["fiche-a"], site.valid["fiche-c"] = hashes["fiche-a"], hashes["fiche-c"]
	site.mu.Unlock()
	e.pollOwn(t0.Add(4*ownEvery + 4*time.Minute))
	e.pollOwn(t0.Add(5*ownEvery + 5*time.Minute))
	if site.count() != 4 {
		t.Fatalf("plus aucun appel quand rien n'est en attente : %v", site.calls)
	}
}

// État gardé au redémarrage : une publication en attente est reprise de
// l'historique, et une fiche validée n'est plus suivie.
func TestOwnPublicationSurvivesRestart(t *testing.T) {
	isolatedConfig(t)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, ev := range []journal.Event{ownEvent("fiche-a", a, "ch-a", false), ownEvent("fiche-b", b, "ch-b", false)} {
		journal.Add(ev)
	}
	e := New(offline())
	if _, ok := e.OwnPublication(Sig{ContentHash: "ch-a", SizeHash: "tch-a", Total: 5000}); !ok {
		t.Fatal("publication en attente perdue")
	}
	e.mu.Lock()
	e.closeOwnLocked(e.own[b], true, "")
	e.mu.Unlock()

	again := New(offline())
	putRow(again, "ligne-a", "ch-a", "/data/a")
	putRow(again, "ligne-b", "ch-b", "/data/b")
	if r := ownRow(t, again, "ligne-a"); r.Own == nil || r.Own.State != "pending" || r.Own.ID != "fiche-a" {
		t.Fatalf("après redémarrage : %+v", r)
	}
	if r := ownRow(t, again, "ligne-b"); r.Own != nil {
		t.Fatalf("fiche validée encore suivie : %+v", r.Own)
	}
}

func TestOwnOnlineButNotSeedingIsIdle(t *testing.T) {
	isolatedConfig(t)
	e := New(offline())
	cases := []struct {
		name   string
		setup  func(e *Engine, hash string)
		idle   bool
		detail string
	}{
		{"en vérification", func(e *Engine, h string) { e.Watch("c1", "pub:1", "Film", "fiche-1", h) }, true, idleText},
		{"seed échoué", func(e *Engine, h string) { e.mu.Lock(); e.final[h] = WatchState{Status: StFailed}; e.mu.Unlock() }, true, idleText},
		{"rien de connu", func(e *Engine, h string) {}, true, idleText},
		{"en seed", func(e *Engine, h string) { e.mu.Lock(); e.final[h] = WatchState{Status: StSeeding}; e.mu.Unlock() }, false, ""},
	}
	for i, tc := range cases {
		hash := strings.Repeat(string(rune('a'+i)), 40)
		id := "fiche-" + tc.name
		e.TrackPublished(ownEvent(id, hash, "ch"+tc.name, false))
		putRow(e, tc.name, "ch"+tc.name, "/data/"+tc.name)
		tc.setup(e, hash)
		e.mu.Lock()
		e.closeOwnLocked(e.own[hash], true, "")
		e.mu.Unlock()
		if r := ownRow(t, e, tc.name); r.Status != StOnV3X || r.Idle != tc.idle || r.Detail != tc.detail {
			t.Fatalf("%s : %s, idle %v : %q", tc.name, r.Status, r.Idle, r.Detail)
		}
	}
}

func TestOwnShownOnGoneAndSameVideoRows(t *testing.T) {
	isolatedConfig(t)
	e := New(offline())
	e.TrackPublished(ownEvent("fiche-1", strings.Repeat("a", 40), "ch1", false))
	for _, st := range []string{StGone, StSameVideo, StSameVideoNo, StNone, StOnV3X, StAdd} {
		putRow(e, st, "ch1", "/data/"+st)
		e.mu.Lock()
		e.rows[st].Status = st
		e.mu.Unlock()
		want := st == StGone || st == StSameVideo || st == StSameVideoNo || st == StNone
		if r := ownRow(t, e, st); (r.Own != nil) != want {
			t.Fatalf("%s : publication %+v, attendue %v", st, r.Own, want)
		}
	}
}

func TestOwnSmallReleaseNotFalsePositive(t *testing.T) {
	isolatedConfig(t)
	e := New(offline())
	ev := ownEvent("fiche-1", strings.Repeat("a", 40), "ch1", false)
	ev.Name, ev.Total = "Petit.Livre.Fictif", 5000
	e.TrackPublished(ev)
	e.mu.Lock()
	defer e.mu.Unlock()
	big := ev
	big.InfoHash, big.Name, big.Total = strings.Repeat("b", 40), "Gros.Film.Fictif", 5<<30
	e.trackOwnLocked(big)
	cases := []struct {
		name string
		sig  Sig
		want bool
	}{
		{"mêmes tailles, autre petit livre", Sig{Name: "Autre.Livre.Fictif", ContentHash: "autre", SizeHash: "tch1", Total: 5000}, false},
		{"mêmes tailles, même nom à la casse près", Sig{Name: "petit livre fictif", ContentHash: "autre", SizeHash: "tch1", Total: 5000}, true},
		{"mêmes fichiers aux mêmes noms", Sig{Name: "Autre", ContentHash: "ch1", SizeHash: "tch1", Total: 5000}, true},
		{"mêmes tailles, gros fichier renommé", Sig{Name: "Renommé", ContentHash: "autre", SizeHash: "tch1", Total: 5 << 30}, true},
	}
	for _, tc := range cases {
		if got := e.ownMatchLocked(&tc.sig) != nil; got != tc.want {
			t.Fatalf("%s : %v, attendu %v", tc.name, got, tc.want)
		}
	}
}

func TestOwnDueOnlyForPendingOrExpired(t *testing.T) {
	isolatedConfig(t)
	e := New(offline())
	now := time.Now()
	e.TrackPublished(ownEvent("fiche-1", strings.Repeat("a", 40), "ch1", true))
	if e.ownDue(now.Add(time.Hour)) {
		t.Fatal("une publication active n'attend rien de V3X")
	}
	if !e.ownDue(now.Add(ownMaxAge + time.Hour)) {
		t.Fatal("une publication active trop ancienne doit être clôturée")
	}
	e.TrackPublished(ownEvent("fiche-2", strings.Repeat("b", 40), "ch2", false))
	if e.ownDue(now) || !e.ownDue(now.Add(ownEvery+time.Minute)) {
		t.Fatal("une publication en attente est interrogée toutes les ownEvery")
	}
}

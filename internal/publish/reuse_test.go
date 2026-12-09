package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/V3x0rV3x/D3X/internal/bencode"
	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/maketorrent"
	"github.com/V3x0rV3x/D3X/internal/pathmap"
	"github.com/V3x0rV3x/D3X/internal/qbit"
	"github.com/V3x0rV3x/D3X/internal/source"
	"github.com/V3x0rV3x/D3X/internal/torrent"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

// clientTorrent : le .torrent que le client aurait gardé pour ce plan, avec
// les vraies empreintes des fichiers.
func clientTorrent(t *testing.T, p *maketorrent.Plan) []byte {
	t.Helper()
	raw, _, err := p.Hash(context.Background(), "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// fakeTorrent : un .torrent du plan avec de fausses empreintes, pour les cas
// où seule la forme compte.
func fakeTorrent(t *testing.T, p *maketorrent.Plan, pl int64) []byte {
	t.Helper()
	raw, err := p.Encode(pl, bytes.Repeat([]byte{0xAB}, int(20*((p.Total+pl-1)/pl))), "test")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// twoFiles : une release de deux fichiers (le dossier Bonus passe avant dans
// le plan), et l'environnement isolé que demande le cache de hachage.
func twoFiles(t *testing.T) (parent, dir string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("AppData", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("HOME", tmp)
	parent = filepath.Join(tmp, "Releases")
	dir = filepath.Join(parent, "Ma.Release.2024.1080p-D3X")
	if err := os.MkdirAll(filepath.Join(dir, "Bonus"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(2))
	for rel, n := range map[string]int{"Ma.Release.2024.1080p-D3X.mkv": 700000, "Bonus/Making-Of.mkv": 300000} {
		data := make([]byte, n)
		r.Read(data)
		if err := os.WriteFile(filepath.Join(dir, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return parent, dir
}

func scan(t *testing.T, dir string) *maketorrent.Plan {
	t.Helper()
	p, err := maketorrent.Scan(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// clientOf : un faux client qui garde ce .torrent pour la release du plan,
// rangée dans le dossier de la release ; mut ajuste son entrée (nil : rien).
func clientOf(t *testing.T, p *maketorrent.Plan, raw []byte, mut func(e *qbit.Torrent)) client.Client {
	t.Helper()
	return clientFor(t, fakeOf(t, p, raw, mut))
}

// noProgress : pour les appels qui ne suivent pas la reprise.
func noProgress(string, int, int) {}

// fakeOf : le faux client de clientOf, avant d'en faire un client.
func fakeOf(t *testing.T, p *maketorrent.Plan, raw []byte, mut func(e *qbit.Torrent)) *fakeClient {
	t.Helper()
	fc := newFakeClient(t)
	e := qbit.Torrent{Hash: "aa11", Name: p.Name, State: "stoppedUP", Progress: 1, Size: p.Total, TotalSize: p.Total, ContentPath: p.Root, SavePath: filepath.Dir(p.Root)}
	if mut != nil {
		mut(&e)
	}
	fc.list["aa11"] = &fakeEnt{Torrent: e, raw: raw}
	return fc
}

func clientFor(t *testing.T, fc *fakeClient) client.Client {
	t.Helper()
	c, err := client.New(client.Options{URL: fc.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// envOfClient : l'environnement d'un seul client, pour reuseFromClients.
func envOfClient(c client.Client) *crossseed.Env {
	return &crossseed.Env{Targets: []crossseed.Target{{ID: "c1", Name: "qBittorrent", Client: c}}}
}

// withNfo ajoute à la release un petit .nfo, plus court qu'un morceau.
func withNfo(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "Film.2024.1080p.WEB.H264-D3X.nfo"), bytes.Repeat([]byte("a"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reuseSetup : ce qui change d'un test de reprise à l'autre.
type reuseSetup struct {
	nfo   bool                  // la release a un petit .nfo
	empty int                   // clients sans torrent, qui seedent la release, réglés avant celui qui garde le .torrent
	mut   func(e *qbit.Torrent) // ajuste l'entrée du client qui garde le .torrent
}

// reuseJob publie la release de release(t) avec un client qui en garde le
// .torrent rendu par build, et rend le job prêt.
func reuseJob(t *testing.T, reuse bool, s reuseSetup, build func(t *testing.T, p *maketorrent.Plan) []byte) *Job {
	t.Helper()
	_, j := reuseManager(t, reuse, s, build)
	return j
}

// reuseManager : reuseJob, avec le gestionnaire qui porte le job.
func reuseManager(t *testing.T, reuse bool, s reuseSetup, build func(t *testing.T, p *maketorrent.Plan) []byte) (*Manager, *Job) {
	t.Helper()
	parent, dir := release(t)
	if s.nfo {
		withNfo(t, dir)
	}
	p := scan(t, dir)
	var targets []crossseed.Target
	for i := 0; i < s.empty; i++ {
		c, err := client.New(client.Options{URL: newFakeClient(t).srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		targets = append(targets, crossseed.Target{ID: fmt.Sprintf("v%d", i), Name: "Vide", Client: c, PathMap: []pathmap.Rule{{From: parent, To: parent}}})
	}
	targets = append(targets, crossseed.Target{ID: "c1", Name: "qBittorrent", Client: clientOf(t, p, build(t, p), s.mut)})
	clients := envWith(newFakeSite(t), func(c *config.Config) { c.ReuseClientTorrent = reuse }, targets...)
	m := New(clients, crossseed.New(clients), "test")
	j, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady || g.State == StError })
	g, _ := m.Get(j.ID)
	if g.State != StReady || g.Error != "" {
		t.Fatalf("état %s, erreur %q", g.State, g.Error)
	}
	return m, g
}

func TestReusable(t *testing.T) {
	_, dir := twoFiles(t)
	p := scan(t, dir)
	if len(p.Files) != 2 || p.Files[0].Rel != "Bonus/Making-Of.mkv" {
		t.Fatalf("plan inattendu : %+v", p.Files)
	}
	with := func(f func(q *maketorrent.Plan)) *maketorrent.Plan {
		q := *p
		q.Files = append([]maketorrent.Entry(nil), p.Files...)
		f(&q)
		return &q
	}
	pad := func() []byte {
		d, err := bencode.Decode(fakeTorrent(t, p, 1<<15))
		if err != nil {
			t.Fatal(err)
		}
		info := d.Root.(bencode.Dict)["info"].(bencode.Dict)
		info["files"] = append(info["files"].([]bencode.Value), bencode.Dict{"length": int64(1), "attr": []byte("p"), "path": []bencode.Value{[]byte(".pad"), []byte("1")}})
		out, err := bencode.Encode(d.Root)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}()
	for _, c := range []struct {
		name string
		raw  []byte
		why  string
	}{
		{"identique", fakeTorrent(t, p, 1<<15), ""},
		{"autre ordre", fakeTorrent(t, with(func(q *maketorrent.Plan) { q.Files[0], q.Files[1] = q.Files[1], q.Files[0] }), 1<<15), ""},
		{"nom différent", fakeTorrent(t, with(func(q *maketorrent.Plan) { q.Name = "Autre.Nom" }), 1<<15), ""},
		{"bourrage", pad, "fichiers de bourrage"},
		{"taille différente", fakeTorrent(t, with(func(q *maketorrent.Plan) { q.Files[0].Size++; q.Total++ }), 1<<15), "1 fichiers du .torrent sans équivalent dans ton dossier"},
		{"un fichier de moins", fakeTorrent(t, with(func(q *maketorrent.Plan) { q.Files = q.Files[:1]; q.Total = q.Files[0].Size }), 1<<15), ""},
		{"pièces trop petites", fakeTorrent(t, p, maketorrent.MinPieceLength/2), "pièces de 16384 octets"},
		{"pièces trop grosses", fakeTorrent(t, p, maketorrent.MaxPieceLength*2), "pièces de 33554432 octets"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tt, err := torrent.Parse(c.raw)
			if err != nil {
				t.Fatal(err)
			}
			files, _, why := reusable(p, tt)
			if why != c.why || (why == "") != (files != nil) {
				t.Fatalf("raison %q, fichiers %v, attendu %q", why, files, c.why)
			}
			for i, f := range files {
				if tt.Files[i].Size != f.Size {
					t.Fatalf("fichier %d hors de l'ordre du .torrent : %s", i, f.Rel)
				}
			}
		})
	}
}

func TestReuseFromClient(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{}, clientTorrent)
	if !j.Reused || j.PieceLength != maketorrent.AutoPieceLength(j.Total) {
		t.Fatalf("reused %v, pièces de %d", j.Reused, j.PieceLength)
	}
}

func TestReuseOff(t *testing.T) {
	if j := reuseJob(t, false, reuseSetup{}, clientTorrent); j.Reused {
		t.Fatal("réglage absent : rien à reprendre")
	}
}

// elsewhere range le torrent du client dans un autre dossier que la release.
func elsewhere(e *qbit.Torrent) {
	e.Name = "Autre." + e.Name
	e.ContentPath, e.SavePath = "/Autre/"+e.Name, "/Autre"
}

func TestReuseFromOtherClient(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{empty: 1}, clientTorrent)
	if j.Client != "v0" {
		t.Fatalf("le client qui seede doit être celui sans torrent : %q", j.Client)
	}
	if !j.Reused {
		t.Fatal("torrent d'un autre client que celui qui seedera : reprise refusée")
	}
}

func TestReuseDifferentData(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{}, func(t *testing.T, p *maketorrent.Plan) []byte {
		raw := clientTorrent(t, p)
		other := make([]byte, p.Files[0].Size)
		rand.New(rand.NewSource(3)).Read(other)
		if err := os.WriteFile(p.Files[0].Abs, other, 0o644); err != nil {
			t.Fatal(err)
		}
		return raw
	})
	if j.Reused {
		t.Fatal("mêmes noms et tailles mais d'autres données : pas de reprise")
	}
}

func TestReuseSmallFileDifferent(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{nfo: true}, func(t *testing.T, p *maketorrent.Plan) []byte {
		raw := clientTorrent(t, p)
		for _, f := range p.Files {
			if filepath.Ext(f.Abs) == ".nfo" {
				if err := os.WriteFile(f.Abs, bytes.Repeat([]byte("b"), int(f.Size)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		return raw
	})
	if j.Reused {
		t.Fatal("même .nfo de même taille mais d'un autre contenu : pas de reprise")
	}
}

func TestReuseFromClientsOtherFileOrder(t *testing.T) {
	_, dir := twoFiles(t)
	p := scan(t, dir)
	q := *p
	q.Files = []maketorrent.Entry{p.Files[1], p.Files[0]}
	c := clientOf(t, p, clientTorrent(t, &q), nil)
	r, _ := reuseFromClients(context.Background(), envOfClient(c), source.Local{}, p, "test", noProgress)
	if r == nil {
		t.Fatal("mêmes fichiers dans un autre ordre : reprise refusée")
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if tt.Files[0].Path != p.Name+"/Ma.Release.2024.1080p-D3X.mkv" || tt.Files[1].Path != p.Name+"/Bonus/Making-Of.mkv" {
		t.Fatalf("le .torrent doit garder l'ordre du client : %+v", tt.Files)
	}
	if p.Files[0].Rel != "Bonus/Making-Of.mkv" {
		t.Fatal("le plan du job ne doit pas changer d'ordre")
	}
}

func TestReuseFromClientsCanceledIsSilent(t *testing.T) {
	_, dir := release(t)
	p := scan(t, dir)
	c := clientOf(t, p, clientTorrent(t, p), nil)
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r, _ := reuseFromClients(ctx, envOfClient(c), source.Local{}, p, "test", noProgress); r != nil {
		t.Fatal("job annulé : pas de reprise")
	}
	if out.Len() != 0 {
		t.Fatalf("job annulé : rien à journaliser, journal %q", out.String())
	}
}

func TestReuseFromClientsDeadlineIsLogged(t *testing.T) {
	_, dir := release(t)
	p := scan(t, dir)
	c := clientOf(t, p, clientTorrent(t, p), nil)
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if r, _ := reuseFromClients(ctx, envOfClient(c), source.Local{}, p, "test", noProgress); r != nil {
		t.Fatal("délai dépassé : pas de reprise")
	}
	if out.Len() == 0 {
		t.Fatal("délai dépassé : le journal doit le dire")
	}
}

// slowSource : une source locale dont chaque lecture prend du temps.
type slowSource struct {
	source.Local
	delay time.Duration
}

func (s slowSource) ReadAt(ctx context.Context, p string, off, n int64) ([]byte, error) {
	time.Sleep(s.delay)
	return s.Local.ReadAt(ctx, p, off, n)
}

func TestReuseCached(t *testing.T) {
	parent, dir := release(t)
	p := scan(t, dir)
	fc := fakeOf(t, p, clientTorrent(t, p), nil)
	target := crossseed.Target{ID: "c1", Name: "qBittorrent", Client: clientFor(t, fc), PathMap: []pathmap.Rule{{From: parent, To: parent}}}
	clients := envWith(newFakeSite(t), func(c *config.Config) { c.ReuseClientTorrent = true }, target)
	m := New(clients, crossseed.New(clients), "test")
	start := func() *Job {
		t.Helper()
		j, err := m.Start(source.Local{}, dir)
		if err != nil {
			t.Fatal(err)
		}
		wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady || g.State == StError })
		g, _ := m.Get(j.ID)
		if g.State != StReady || !g.Reused {
			t.Fatalf("état %s, erreur %q, reused %v", g.State, g.Error, g.Reused)
		}
		return g
	}
	start()
	fc.mu.Lock()
	first := fc.exports
	fc.mu.Unlock()
	if first == 0 {
		t.Fatal("le premier job doit exporter le .torrent du client")
	}
	start()
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if fc.exports != first {
		t.Fatalf("le second job doit venir du cache : %d exports au lieu de %d", fc.exports, first)
	}
}

func TestReuseProgress(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{nfo: true}, clientTorrent)
	if !j.Reused || j.Reusing {
		t.Fatalf("reused %v, reusing %v", j.Reused, j.Reusing)
	}
	if j.ReuseClient != "qBittorrent" {
		t.Fatalf("client trouvé %q", j.ReuseClient)
	}
	if j.ReuseTotal <= 0 || j.ReuseDone != j.ReuseTotal {
		t.Fatalf("morceaux relus %d sur %d", j.ReuseDone, j.ReuseTotal)
	}
}

func TestReuseSlowDiskNotCut(t *testing.T) {
	old := reuseClientTimeout
	reuseClientTimeout = 50 * time.Millisecond
	defer func() { reuseClientTimeout = old }()
	_, dir := release(t)
	p := scan(t, dir)
	c := clientOf(t, p, clientTorrent(t, p), nil)
	src := slowSource{delay: 40 * time.Millisecond}
	start := time.Now()
	if r, _ := reuseFromClients(context.Background(), envOfClient(c), src, p, "test", noProgress); r == nil {
		t.Fatal("une relecture plus lente que le délai des clients ne doit pas être coupée")
	}
	if time.Since(start) <= reuseClientTimeout {
		t.Fatal("la source n'était pas plus lente que le délai : le test ne prouve rien")
	}
}

// mkRelease écrit un dossier de release dans parent, fichiers rel -> contenu.
func mkRelease(t *testing.T, parent, name string, files map[string][]byte) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	for rel, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func randBytes(seed int64, n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func isolate(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("AppData", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("HOME", tmp)
	return filepath.Join(tmp, "Releases")
}

// reuseRun : le client garde le .torrent de clientDir, on reprend pour localDir.
func reuseRun(t *testing.T, clientDir, localDir string) (r *reuse, local *maketorrent.Plan) {
	t.Helper()
	cp := scan(t, clientDir)
	local = scan(t, localDir)
	c := clientOf(t, cp, clientTorrent(t, cp), seeding(local, cp.Total))
	r, _ = reuseFromClients(context.Background(), envOfClient(c), source.Local{}, local, "test", noProgress)
	return r, local
}

func TestReuseRenamedRoot(t *testing.T) {
	parent := isolate(t)
	files := map[string][]byte{"Fictive.Show.S01E01.mkv": randBytes(1, 1<<20), "Fictive.Show.S01E02.mkv": randBytes(2, 1<<20+7)}
	cd := mkRelease(t, parent, "Fictive.Show.2011.S01.1080p-D3X", files)
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", files)
	r, _ := reuseRun(t, cd, ld)
	if r == nil {
		t.Fatal("même contenu sous un autre nom de dossier : reprise refusée")
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if tt.Name != "Fictive.Show.2011.S01.1080p-D3X" {
		t.Fatalf("le .torrent doit garder le nom du client : %q", tt.Name)
	}
	name, skipped := r.Name, r.Skipped
	if name != tt.Name || len(skipped) != 0 {
		t.Fatalf("nom %q, ignorés %v", name, skipped)
	}
}

func TestReuseRenamedFiles(t *testing.T) {
	parent := isolate(t)
	a, b := randBytes(1, 1<<20), randBytes(2, 1<<20+7)
	cd := mkRelease(t, parent, "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Fictive.Show.S01E02.mkv": b})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Ep1.mkv": a, "Sub/Ep2.mkv": b})
	r, _ := reuseRun(t, cd, ld)
	if r == nil {
		t.Fatal("fichiers renommés de tailles distinctes : reprise refusée")
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, f := range tt.Files {
		got[f.Path] = f.Size
	}
	want := map[string]int64{tt.Name + "/Fictive.Show.S01E01.mkv": int64(len(a)), tt.Name + "/Fictive.Show.S01E02.mkv": int64(len(b))}
	if len(got) != 2 || got[tt.Name+"/Fictive.Show.S01E01.mkv"] != want[tt.Name+"/Fictive.Show.S01E01.mkv"] || got[tt.Name+"/Fictive.Show.S01E02.mkv"] != want[tt.Name+"/Fictive.Show.S01E02.mkv"] {
		t.Fatalf("chemins du client attendus, reçu %v", got)
	}
	if r.Name != "" || len(r.Skipped) != 0 {
		t.Fatalf("nom %q, ignorés %v", r.Name, r.Skipped)
	}
}

func TestReuseExtraAnnexIgnored(t *testing.T) {
	parent := isolate(t)
	files := map[string][]byte{"Fictive.Show.S01E01.mkv": randBytes(1, 1<<20), "Fictive.Show.S01E02.mkv": randBytes(2, 1<<20+7)}
	cd := mkRelease(t, parent, "Fictive.Show.2011.S01.1080p-D3X", files)
	withNfo := map[string][]byte{"Fictive.Show.S01E01.mkv": files["Fictive.Show.S01E01.mkv"], "Fictive.Show.S01E02.mkv": files["Fictive.Show.S01E02.mkv"], "Fictive.Show.S01.nfo": []byte("fait main")}
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", withNfo)
	r, _ := reuseRun(t, cd, ld)
	if r == nil {
		t.Fatal("un .nfo en plus : reprise refusée")
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(tt.Files) != 2 {
		t.Fatalf("le .nfo ne doit pas être dans le .torrent : %+v", tt.Files)
	}
	skipped := r.Skipped
	if len(skipped) != 1 || skipped[0] != "Fictive.Show.S01.nfo" {
		t.Fatalf("ignorés %v", skipped)
	}
}

func TestReuseSameSizeSwapped(t *testing.T) {
	parent := isolate(t)
	x, y := randBytes(1, 3<<20), randBytes(2, 3<<20)
	cd := mkRelease(t, parent, "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": x, "Fictive.Show.S01E02.mkv": y})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": y, "Fictive.Show.S01E02.mkv": x})
	r, _ := reuseRun(t, cd, ld)
	if r == nil {
		return
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	swap := map[string]string{tt.Name + "/Fictive.Show.S01E01.mkv": "Fictive.Show.S01E02.mkv", tt.Name + "/Fictive.Show.S01E02.mkv": "Fictive.Show.S01E01.mkv"}
	for _, f := range tt.Files {
		full := filepath.Join(ld, swap[f.Path])
		n, err := tt.VerifyFile(f, 1000, func(off, size int64) ([]byte, error) {
			b, err := os.ReadFile(full)
			if err != nil {
				return nil, err
			}
			return b[off : off+size], nil
		})
		if err != nil || n <= 0 {
			t.Fatalf("%s : données fausses (n=%d, err=%v)", f.Path, n, err)
		}
	}
}

// renamedPlan : le plan de p sous un autre nom racine et un autre nom de fichier.
func renamedPlan(p *maketorrent.Plan) *maketorrent.Plan {
	q := *p
	q.Name = "Autre.Nom.2024.1080p-D3X"
	q.Files = []maketorrent.Entry{{Rel: "Autre.Nom.2024.1080p-D3X.mkv", Abs: p.Files[0].Abs, Size: p.Files[0].Size, ModTime: p.Files[0].ModTime}}
	return &q
}

// renamedManager : un gestionnaire dont le client garde le .torrent de la
// release sous d'autres noms ; site est le faux V3X.
func renamedManager(t *testing.T, dir, parent string, site *fakeSite) (*Manager, *fakeClient, *torrent.Torrent) {
	t.Helper()
	p := scan(t, dir)
	raw := clientTorrent(t, renamedPlan(p))
	tt, err := torrent.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if tt.ContentHash == p.ContentHash {
		t.Fatal("le .torrent renommé doit avoir une autre signature que le plan")
	}
	fc := fakeOf(t, p, raw, nil)
	target := crossseed.Target{ID: "c1", Name: "qBittorrent", Client: clientFor(t, fc), PathMap: []pathmap.Rule{{From: parent, To: parent}}}
	clients := envWith(site, func(c *config.Config) { c.ReuseClientTorrent = true }, target)
	return New(clients, crossseed.New(clients), "test"), fc, tt
}

func startReused(t *testing.T, m *Manager, dir string) *Job {
	t.Helper()
	j, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady || g.State == StError })
	g, _ := m.Get(j.ID)
	if g.State != StReady || !g.Reused {
		t.Fatalf("état %s, erreur %q, reused %v", g.State, g.Error, g.Reused)
	}
	return g
}

func TestReuseDuplicateBySignature(t *testing.T) {
	parent, dir := release(t)
	var want string
	site := &fakeSite{}
	site.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Items []v3x.MatchItem `json:"items"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Items) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var match any
		if in.Items[0].ContentHash == want {
			match = v3x.Match{Kind: "exact", ID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Autre.Nom.2024.1080p-D3X"}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"key": "0", "match": match}}})
	}))
	t.Cleanup(site.srv.Close)
	m, _, tt := renamedManager(t, dir, parent, site)
	want = tt.ContentHash
	j := startReused(t, m, dir)
	if j.Duplicate == nil || j.Duplicate.Kind != "exact" || j.Gone != nil || j.DupError != "" {
		t.Fatalf("doublon attendu par la signature du .torrent repris : %+v, gone %+v, erreur %q", j.Duplicate, j.Gone, j.DupError)
	}
}

func TestReuseCachedRenamed(t *testing.T) {
	parent, dir := release(t)
	m, fc, _ := renamedManager(t, dir, parent, newFakeSite(t))
	startReused(t, m, dir)
	fc.mu.Lock()
	first := fc.exports
	fc.mu.Unlock()
	if first == 0 {
		t.Fatal("le premier job doit exporter le .torrent du client")
	}
	startReused(t, m, dir)
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if fc.exports != first {
		t.Fatalf("le second job doit venir du cache : %d exports au lieu de %d", fc.exports, first)
	}
}

func TestReuseFicheSize(t *testing.T) {
	m, j := reuseManager(t, true, reuseSetup{nfo: true}, func(t *testing.T, p *maketorrent.Plan) []byte {
		q := *p
		q.Files = nil
		q.Total = 0
		for _, f := range p.Files {
			if filepath.Ext(f.Abs) != ".nfo" {
				q.Files = append(q.Files, f)
				q.Total += f.Size
			}
		}
		return clientTorrent(t, &q)
	})
	g, _ := m.Get(j.ID)
	tt, err := torrent.Parse(g.raw)
	if err != nil || !g.Reused || len(tt.Files) != 1 {
		t.Fatalf("reprise attendue d'un .torrent sans le .nfo : %v, reused %v", err, g.Reused)
	}
	d, ok := m.Download(j.ID)
	if !ok || d.TotalSize != tt.Total || d.FileCount != len(tt.Files) {
		t.Fatalf("fiche : %d octets, %d fichiers, attendu %d et %d", d.TotalSize, d.FileCount, tt.Total, len(tt.Files))
	}
	if total, files := g.TorrentSize(); total != tt.Total || files != len(tt.Files) {
		t.Fatalf("taille du .torrent envoyé : %d octets, %d fichiers", total, files)
	}
}

func TestReuseNonUTF8Refused(t *testing.T) {
	cases := map[string]string{
		"non UTF-8": "Fictive.\xe9.S01E01.mkv",
		"tronqué":   strings.Repeat(strings.Repeat("N", 200)+"/", 6) + "Ep.mkv",
	}
	for name, file := range cases {
		t.Run(name, func(t *testing.T) {
			parent := isolate(t)
			data := randBytes(1, 1<<20)
			cd := mkRelease(t, parent, "Fictive.Show.S01.1080p-D3X", map[string][]byte{file: data})
			ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": data})
			var out bytes.Buffer
			log.SetOutput(&out)
			defer log.SetOutput(os.Stderr)
			if r, _ := reuseRun(t, cd, ld); r != nil {
				t.Fatal("nom du .torrent du client altéré par la lecture : pas de reprise")
			}
			if !strings.Contains(out.String(), "UTF-8") {
				t.Fatalf("le journal doit dire pourquoi : %q", out.String())
			}
		})
	}
}

// seeding : le client seede ce plan local : son torrent a le contenu du dossier,
// sous un autre nom.
func seeding(local *maketorrent.Plan, total int64) func(e *qbit.Torrent) {
	return func(e *qbit.Torrent) {
		e.ContentPath, e.SavePath, e.Size, e.TotalSize = local.Root, filepath.Dir(local.Root), total, total
	}
}

func TestReuseByContentPath(t *testing.T) {
	parent := isolate(t)
	files := map[string][]byte{"Fictive.Show.S01E01.mkv": randBytes(1, 1<<20), "Fictive.Show.S01E02.mkv": randBytes(2, 1<<20+7)}
	cd := mkRelease(t, parent, "Fictive.Show.2013.INTEGRALE", files)
	ld := mkRelease(t, parent+"/local", "Fictive.Show.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": files["Fictive.Show.S01E01.mkv"], "Fictive.Show.S01E02.mkv": files["Fictive.Show.S01E02.mkv"], "Fictive.Show.nfo": []byte("fait main")})
	cp, local := scan(t, cd), scan(t, ld)
	fc := fakeOf(t, cp, clientTorrent(t, cp), seeding(local, cp.Total+1<<30))
	fc.list["bb22"] = &fakeEnt{Torrent: qbit.Torrent{Hash: "bb22", Name: "Autre", State: "stoppedUP", Progress: 1, Size: local.Total, TotalSize: local.Total, ContentPath: "/Autre/Autre", SavePath: "/Autre"}, raw: []byte("pas un torrent")}
	r, _ := reuseFromClients(context.Background(), envOfClient(clientFor(t, fc)), source.Local{}, local, "test", noProgress)
	if r == nil {
		t.Fatal("torrent qui seede le dossier, de taille hors fenêtre : reprise refusée")
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if tt.Name != "Fictive.Show.2013.INTEGRALE" || len(tt.Files) != 2 {
		t.Fatalf("nom %q, fichiers %+v", tt.Name, tt.Files)
	}
	if fc.exports != 1 {
		t.Fatalf("le torrent qui seede le dossier passe avant : %d exports", fc.exports)
	}
}

func TestReuseByContentPathMismatchFallsBack(t *testing.T) {
	parent := isolate(t)
	a, b := randBytes(1, 1<<20), randBytes(2, 1<<20+7)
	cd := mkRelease(t, parent, "Fictive.Show.2013.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Fictive.Show.S01E03.mkv": randBytes(3, 1<<20+9)})
	od := mkRelease(t, parent, "Fictive.Show.AUTRE", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Fictive.Show.S01E02.mkv": b})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Fictive.Show.S01E02.mkv": b})
	cp, op, local := scan(t, cd), scan(t, od), scan(t, ld)
	fc := fakeOf(t, cp, clientTorrent(t, cp), seeding(local, cp.Total))
	fc.list["bb22"] = &fakeEnt{Torrent: qbit.Torrent{Hash: "bb22", Name: op.Name, State: "stoppedUP", Progress: 1, Size: op.Total, TotalSize: op.Total, ContentPath: op.Root, SavePath: parent}, raw: clientTorrent(t, op)}
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	r, _ := reuseFromClients(context.Background(), envOfClient(clientFor(t, fc)), source.Local{}, local, "test", noProgress)
	if r != nil {
		t.Fatal("le torrent du dossier ne correspond pas : pas de reprise, un autre torrent de même taille n'est pas candidat")
	}
	if !strings.Contains(out.String(), "torrent qui seede ce dossier aa11 ne correspond pas") {
		t.Fatalf("refus du torrent du dossier non journalisé : %q", out.String())
	}
	if fc.exports != 1 {
		t.Fatalf("%d exports, 1 attendu", fc.exports)
	}
}

func TestReuseSubfolderTorrentNotWhole(t *testing.T) {
	parent := isolate(t)
	a, b := randBytes(1, 1<<20), randBytes(2, 3<<20)
	ld := mkRelease(t, parent+"/local", "Fictive.Show.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Sub/Fictive.Show.S01E02.mkv": b})
	sub := scan(t, filepath.Join(ld, "Sub"))
	local := scan(t, ld)
	fc := fakeOf(t, sub, clientTorrent(t, sub), func(e *qbit.Torrent) {
		e.ContentPath, e.SavePath = sub.Root, ld
	})
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	if r, _ := reuseFromClients(context.Background(), envOfClient(clientFor(t, fc)), source.Local{}, local, "test", noProgress); r != nil {
		t.Fatal("un torrent qui seede un sous-dossier ne couvre pas la release")
	}
	if fc.exports != 0 || strings.Contains(out.String(), "torrent qui seede ce dossier") {
		t.Fatalf("sous-dossier pris pour la release : %d exports, %q", fc.exports, out.String())
	}
}

func TestReuseSingleFileByContentPath(t *testing.T) {
	parent := isolate(t)
	data := randBytes(1, 3<<20)
	cd := filepath.Join(parent, "Fictive.Film.2013.mkv")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cd, data, 0o644); err != nil {
		t.Fatal(err)
	}
	ld := parent + "/local/Fictive.Film.mkv"
	if err := os.MkdirAll(filepath.Dir(ld), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ld, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cp, local := scan(t, cd), scan(t, ld)
	fc := fakeOf(t, cp, clientTorrent(t, cp), seeding(local, cp.Total+1<<30))
	r, _ := reuseFromClients(context.Background(), envOfClient(clientFor(t, fc)), source.Local{}, local, "test", noProgress)
	if r == nil {
		t.Fatal("fichier seul seedé par le client : reprise refusée")
	}
	if tt, err := torrent.Parse(r.Raw); err != nil || tt.Name != "Fictive.Film.2013.mkv" {
		t.Fatalf("nom %v %v", tt, err)
	}
}

// matchSite : un faux V3X dont la recherche de doublon répond selon la
// signature demandée.
func matchSite(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, hash string)) *fakeSite {
	t.Helper()
	site := &fakeSite{}
	site.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Items []v3x.MatchItem `json:"items"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Items) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		answer(w, r, in.Items[0].ContentHash)
	}))
	t.Cleanup(site.srv.Close)
	return site
}

func matchJSON(w http.ResponseWriter, match any) {
	json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"key": "0", "match": match}}})
}

func TestReuseKeepsFirstDuplicate(t *testing.T) {
	exact := v3x.Match{Kind: "exact", ID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Film.2024.1080p.WEB.H264-D3X"}
	gone := v3x.Match{Kind: "gone", Gone: &v3x.Gone{Name: "Autre.Nom.2024.1080p-D3X", Status: "removed"}}
	for _, c := range []struct {
		name   string
		second func(w http.ResponseWriter)
		gone   bool
		err    bool
	}{
		{"seconde vide", func(w http.ResponseWriter) { matchJSON(w, nil) }, false, false},
		{"seconde en échec", func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }, false, false},
		{"seconde fiche retirée", func(w http.ResponseWriter) { matchJSON(w, gone) }, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent, dir := release(t)
			var want string
			site := matchSite(t, func(w http.ResponseWriter, r *http.Request, hash string) {
				if hash == want {
					c.second(w)
					return
				}
				matchJSON(w, exact)
			})
			m, _, tt := renamedManager(t, dir, parent, site)
			want = tt.ContentHash
			j := startReused(t, m, dir)
			if j.Duplicate == nil || j.Duplicate.ID != exact.ID || (j.Gone != nil) != c.gone || j.DupError != "" {
				t.Fatalf("doublon de la release à garder : %+v, gone %+v, erreur %q", j.Duplicate, j.Gone, j.DupError)
			}
		})
	}
	t.Run("première retirée, seconde en échec", func(t *testing.T) {
		parent, dir := release(t)
		var want string
		site := matchSite(t, func(w http.ResponseWriter, r *http.Request, hash string) {
			if hash == want {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			matchJSON(w, gone)
		})
		m, _, tt := renamedManager(t, dir, parent, site)
		want = tt.ContentHash
		j := startReused(t, m, dir)
		if j.Gone == nil || j.Duplicate != nil || j.DupError != "" {
			t.Fatalf("fiche retirée à garder : %+v, gone %+v, erreur %q", j.Duplicate, j.Gone, j.DupError)
		}
	})
	t.Run("première propre, seconde en échec", func(t *testing.T) {
		parent, dir := release(t)
		var want string
		site := matchSite(t, func(w http.ResponseWriter, r *http.Request, hash string) {
			if hash == want {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			matchJSON(w, nil)
		})
		m, _, tt := renamedManager(t, dir, parent, site)
		want = tt.ContentHash
		j := startReused(t, m, dir)
		if j.Duplicate != nil || j.Gone != nil || j.DupError == "" {
			t.Fatalf("la signature reprise n'a pas été vérifiée : %+v, %+v, erreur %q", j.Duplicate, j.Gone, j.DupError)
		}
	})
}

func TestReuseDupSearchCanceled(t *testing.T) {
	t.Run("annulation du job", func(t *testing.T) {
		parent, dir := release(t)
		var want string
		started, done := make(chan struct{}), make(chan bool, 1)
		site := matchSite(t, func(w http.ResponseWriter, r *http.Request, hash string) {
			if hash != want {
				matchJSON(w, nil)
				return
			}
			close(started)
			select {
			case <-r.Context().Done():
				done <- true
			case <-time.After(3 * time.Second):
				done <- false
			}
		})
		m, _, tt := renamedManager(t, dir, parent, site)
		want = tt.ContentHash
		j, err := m.Start(source.Local{}, dir)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("la seconde recherche n'a pas commencé")
		}
		m.Cancel(j.ID)
		if !<-done {
			t.Fatal("la recherche du doublon continue après l'annulation du job")
		}
	})
}

// countHash : une source locale qui compte les hachages lancés.
type countHash struct {
	source.Local
	n *atomic.Int32
}

func (s countHash) Hash(ctx context.Context, p *maketorrent.Plan, ex []string, by string, pr maketorrent.Progress) ([]byte, bool, error) {
	s.n.Add(1)
	return s.Local.Hash(ctx, p, ex, by, pr)
}

func TestReuseRefusedWhileFolderIncomplete(t *testing.T) {
	t.Run("un autre client complet ne l'efface pas", func(t *testing.T) {
		parent := isolate(t)
		a := randBytes(1, 1<<20)
		cd := mkRelease(t, parent, "Fictive.Show.2013.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a})
		ld := mkRelease(t, parent+"/local", "Fictive.Show.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a})
		cp, local := scan(t, cd), scan(t, ld)
		partial := fakeOf(t, cp, clientTorrent(t, cp), func(e *qbit.Torrent) {
			seeding(local, cp.Total)(e)
			e.Progress = 0.5
		})
		env := &crossseed.Env{Targets: []crossseed.Target{
			{ID: "c2", Name: "Autre", Client: clientFor(t, fakeOf(t, cp, clientTorrent(t, cp), seeding(local, cp.Total)))},
			{ID: "c1", Name: "qBittorrent", Client: clientFor(t, partial)},
		}}
		if r, _ := reuseFromClients(context.Background(), env, source.Local{}, local, "test", noProgress); r != nil {
			t.Fatal("un torrent du dossier est incomplet : pas de reprise, quel que soit l'ordre des clients")
		}
	})
}

func TestReuseSeedingTorrentIgnoresAnyExtra(t *testing.T) {
	parent := isolate(t)
	a := randBytes(1, 1<<20)
	cd := mkRelease(t, parent, "Fictive.Show.2013.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Fictive.Show.fr.srt": []byte("sous-titres"), "Bonus.mkv": randBytes(2, 2<<20)})
	cp, local := scan(t, cd), scan(t, ld)
	fc := fakeOf(t, cp, clientTorrent(t, cp), seeding(local, cp.Total))
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	r, _ := reuseFromClients(context.Background(), envOfClient(clientFor(t, fc)), source.Local{}, local, "test", noProgress)
	if r == nil {
		t.Fatal("le torrent qui seede le dossier fait foi : reprise refusée")
	}
	tt, err := torrent.Parse(r.Raw)
	if err != nil || len(tt.Files) != 1 {
		t.Fatalf("le .torrent garde les fichiers du client : %v %+v", err, tt)
	}
	skipped := r.Skipped
	if len(skipped) != 2 || !strings.Contains(out.String(), "laissés hors du .torrent : ") || !strings.Contains(out.String(), "Bonus.mkv") || !strings.Contains(out.String(), "Fictive.Show.fr.srt") {
		t.Fatalf("ignorés %v, journal %q", skipped, out.String())
	}
}

func TestReuseOtherFolderNotCandidate(t *testing.T) {
	parent := isolate(t)
	data := randBytes(1, 1<<20)
	cd := mkRelease(t, parent, "Fictive.Show.2013.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": data})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.INTEGRALE", map[string][]byte{"Fictive.Show.S01E01.mkv": data})
	cp, local := scan(t, cd), scan(t, ld)
	fc := fakeOf(t, cp, clientTorrent(t, cp), elsewhere)
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	if r, busy := reuseFromClients(context.Background(), envOfClient(clientFor(t, fc)), source.Local{}, local, "test", noProgress); r != nil || busy != "" {
		t.Fatal("un torrent des mêmes fichiers, rangé dans un autre dossier, n'est pas candidat")
	}
	if fc.exports != 0 || !strings.Contains(out.String(), "aucun torrent de tes clients ne seede ce dossier : hachage complet") {
		t.Fatalf("%d exports, journal %q", fc.exports, out.String())
	}
}

func TestStartReturnsCopy(t *testing.T) {
	_, dir := release(t)
	m, _, _ := busyManager(t, dir, nil)
	j, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	live := m.jobs[j.ID]
	m.mu.Unlock()
	if live == nil || j == live {
		t.Fatal("Start doit rendre une copie : le job vivant est écrit par le hachage")
	}
	j.Name = "Autre"
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State != StHashing })
	if g, _ := m.Get(j.ID); g.Name == "Autre" {
		t.Fatal("la copie rendue par Start ne doit pas écrire dans le job vivant")
	}
}

func TestReuseFicheName(t *testing.T) {
	parent, dir := release(t)
	m, _, tt := renamedManager(t, dir, parent, newFakeSite(t))
	j := startReused(t, m, dir)
	d, ok := m.Download(j.ID)
	if !ok || d.Name != tt.Name || d.Name == j.Name {
		t.Fatalf("la fiche doit porter le nom racine du .torrent repris : %q (dossier %q, .torrent %q)", d.Name, j.Name, tt.Name)
	}
	m2, j2 := reuseManager(t, false, reuseSetup{}, clientTorrent)
	if d, ok := m2.Download(j2.ID); !ok || d.Name != j2.Name {
		t.Fatalf("sans reprise, la fiche garde le nom du dossier : %q", d.Name)
	}
}

func TestReuseKeepsFirstDupError(t *testing.T) {
	exact := v3x.Match{Kind: "exact", ID: "bbbbbbbb-0000-4000-8000-000000000002", Name: "Autre.Nom.2024.1080p-D3X"}
	for _, c := range []struct {
		name   string
		second func(w http.ResponseWriter)
		dup    bool
	}{
		{"seconde vide", func(w http.ResponseWriter) { matchJSON(w, nil) }, false},
		{"seconde en échec", func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }, false},
		{"seconde trouve un doublon", func(w http.ResponseWriter) { matchJSON(w, exact) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent, dir := release(t)
			var want string
			site := matchSite(t, func(w http.ResponseWriter, r *http.Request, hash string) {
				if hash == want {
					c.second(w)
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
			})
			m, _, tt := renamedManager(t, dir, parent, site)
			want = tt.ContentHash
			j := startReused(t, m, dir)
			if j.DupError == "" || (j.Duplicate != nil) != c.dup {
				t.Fatalf("la signature du dossier n'a jamais été vérifiée : erreur %q, doublon %+v", j.DupError, j.Duplicate)
			}
		})
	}
}

// busyManager : un gestionnaire dont le client garde le .torrent de la release
// dans l'état que règle mut, avec une source qui compte les hachages.
func busyManager(t *testing.T, dir string, mut func(e *qbit.Torrent)) (*Manager, *atomic.Int32, *fakeClient) {
	t.Helper()
	p := scan(t, dir)
	fc := fakeOf(t, p, clientTorrent(t, p), mut)
	target := crossseed.Target{ID: "c1", Name: "qBittorrent", Client: clientFor(t, fc)}
	clients := envWith(newFakeSite(t), func(c *config.Config) { c.ReuseClientTorrent = true }, target)
	return New(clients, crossseed.New(clients), "test"), new(atomic.Int32), fc
}

func TestReuseBusyMessages(t *testing.T) {
	for _, c := range []struct {
		name string
		mut  func(e *qbit.Torrent)
		want string
	}{
		{"en téléchargement", func(e *qbit.Torrent) { e.State, e.Progress = "downloading", 0.5 }, "qBittorrent télécharge encore ce dossier (50 %) : attends la fin du téléchargement"},
		{"en vérification", func(e *qbit.Torrent) { e.State, e.Progress = "checkingUP", 0.5 }, "qBittorrent vérifie ce dossier : attends la fin de la vérification"},
		{"arrêté incomplet", func(e *qbit.Torrent) { e.State, e.Progress = "stoppedDL", 0.5 }, "le torrent de qBittorrent qui seede ce dossier est incomplet (50 %) et arrêté : termine-le ou retire-le"},
		{"fichiers décochés", func(e *qbit.Torrent) { e.Size = e.TotalSize / 2 }, "des fichiers du torrent de qBittorrent qui seede ce dossier sont décochés : coche-les et laisse-le finir"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, dir := release(t)
			m, hashed, _ := busyManager(t, dir, c.mut)
			j, err := m.Start(countHash{n: hashed}, dir)
			if err != nil {
				t.Fatal(err)
			}
			wait(t, func() bool { g, _ := m.Get(j.ID); return g.State != StHashing })
			g, _ := m.Get(j.ID)
			if g.State != StError || !g.FolderBusy || g.Error != c.want || hashed.Load() != 0 {
				t.Fatalf("état %s, occupé %v, erreur %q, %d hachages, attendu %q", g.State, g.FolderBusy, g.Error, hashed.Load(), c.want)
			}
		})
	}
}

func TestReuseSkipsSeederWithDeselectedFiles(t *testing.T) {
	_, dir := release(t)
	m, hashed, fc := busyManager(t, dir, nil)
	fc.mu.Lock()
	other := *fc.list["aa11"]
	other.Hash = "bb22"
	other.Size = other.TotalSize / 2
	fc.list["bb22"] = &other
	fc.mu.Unlock()
	j, err := m.Start(countHash{n: hashed}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State != StHashing })
	g, _ := m.Get(j.ID)
	if !g.Reused || g.FolderBusy || hashed.Load() != 0 {
		t.Fatalf("un torrent complet seede aussi le dossier : il doit servir (%s, repris %v, occupé %v, %q, %d hachages)", g.State, g.Reused, g.FolderBusy, g.Error, hashed.Load())
	}
}

func TestReuseCacheNeedsSeedingTorrent(t *testing.T) {
	_, dir := release(t)
	m, _, fc := busyManager(t, dir, nil)
	start := func() *Job {
		t.Helper()
		j, err := m.Start(source.Local{}, dir)
		if err != nil {
			t.Fatal(err)
		}
		wait(t, func() bool { g, _ := m.Get(j.ID); return g.State != StHashing })
		g, _ := m.Get(j.ID)
		return g
	}
	exports := func() int {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		return fc.exports
	}
	if g := start(); !g.Reused {
		t.Fatalf("première reprise : %s %q", g.State, g.Error)
	}
	first := exports()
	fc.mu.Lock()
	e := fc.list["aa11"]
	delete(fc.list, "aa11")
	e.Hash = "bb22"
	fc.list["bb22"] = e
	fc.mu.Unlock()
	if g := start(); !g.Reused || exports() == first {
		t.Fatalf("un autre torrent seede le dossier : le cache ne vaut plus (repris %v, %d exports après %d)", g.Reused, exports(), first)
	}
	fc.mu.Lock()
	e.Progress = 0.5
	fc.mu.Unlock()
	if g := start(); g.State != StError || !g.FolderBusy {
		t.Fatalf("torrent incomplet : le cache ne doit pas passer outre (%s, occupé %v)", g.State, g.FolderBusy)
	}
	fc.mu.Lock()
	delete(fc.list, "bb22")
	fc.mu.Unlock()
	before := exports()
	if g := start(); g.Reused || g.State != StReady || exports() != before {
		t.Fatalf("aucun torrent ne seede le dossier : hachage normal (repris %v, %s)", g.Reused, g.State)
	}
}

func TestLotNeverReuses(t *testing.T) {
	parent, dir := release(t)
	m, fc, _ := renamedManager(t, dir, parent, newFakeSite(t))
	j, err := m.StartCtx(context.Background(), source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady || g.State == StError })
	if g, _ := m.Get(j.ID); g.State != StReady || g.Reused || g.Reusing || g.TorrentFiles != 0 || fc.exports != 0 {
		t.Fatalf("le Lot hache toujours : état %s, erreur %q, repris %v, %d exports", g.State, g.Error, g.Reused, fc.exports)
	}
	startReused(t, m, dir)
	if fc.exports != 1 {
		t.Fatalf("Publier reprend toujours : %d exports", fc.exports)
	}
}

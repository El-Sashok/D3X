package publish

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != StReady || j.Error != "" {
		t.Fatalf("état %s, erreur %q", j.State, j.Error)
	}
	return j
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
		{"un fichier de moins", fakeTorrent(t, with(func(q *maketorrent.Plan) { q.Files = q.Files[:1]; q.Total = q.Files[0].Size }), 1<<15), "fichier en plus qui n'est pas une annexe : Ma.Release.2024.1080p-D3X.mkv"},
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
func elsewhere(e *qbit.Torrent) { e.ContentPath, e.SavePath = "/Autre/"+e.Name, "/Autre" }

func TestReuseFromOtherClient(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{empty: 1, mut: elsewhere}, clientTorrent)
	if j.Client != "v0" {
		t.Fatalf("le client qui seede doit être celui sans torrent : %q", j.Client)
	}
	if !j.Reused {
		t.Fatal("torrent d'un autre client que celui qui seedera : reprise refusée")
	}
}

func TestReuseElsewhereIncomplete(t *testing.T) {
	j := reuseJob(t, true, reuseSetup{mut: func(e *qbit.Torrent) {
		elsewhere(e)
		e.Progress, e.Size = 0.5, e.TotalSize-1
	}}, clientTorrent)
	if !j.Reused {
		t.Fatal("torrent rangé ailleurs, à 50 %, avec un fichier décoché : reprise refusée")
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
	raw, _, ok := reuseFromClients(context.Background(), envOfClient(c), source.Local{}, p, "test", noProgress)
	if !ok {
		t.Fatal("mêmes fichiers dans un autre ordre : reprise refusée")
	}
	tt, err := torrent.Parse(raw)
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
	if _, _, ok := reuseFromClients(ctx, envOfClient(c), source.Local{}, p, "test", noProgress); ok {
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
	if _, _, ok := reuseFromClients(ctx, envOfClient(c), source.Local{}, p, "test", noProgress); ok {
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
	if _, _, ok := reuseFromClients(context.Background(), envOfClient(c), src, p, "test", noProgress); !ok {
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
func reuseRun(t *testing.T, clientDir, localDir string) (raw []byte, local *maketorrent.Plan, ok bool) {
	t.Helper()
	cp := scan(t, clientDir)
	local = scan(t, localDir)
	c := clientOf(t, cp, clientTorrent(t, cp), nil)
	raw, _, ok = reuseFromClients(context.Background(), envOfClient(c), source.Local{}, local, "test", noProgress)
	return raw, local, ok
}

func TestReuseRenamedRoot(t *testing.T) {
	parent := isolate(t)
	files := map[string][]byte{"Fictive.Show.S01E01.mkv": randBytes(1, 1<<20), "Fictive.Show.S01E02.mkv": randBytes(2, 1<<20+7)}
	cd := mkRelease(t, parent, "Fictive.Show.2011.S01.1080p-D3X", files)
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", files)
	raw, local, ok := reuseRun(t, cd, ld)
	if !ok {
		t.Fatal("même contenu sous un autre nom de dossier : reprise refusée")
	}
	tt, err := torrent.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if tt.Name != "Fictive.Show.2011.S01.1080p-D3X" {
		t.Fatalf("le .torrent doit garder le nom du client : %q", tt.Name)
	}
	name, skipped := reuseDiff(raw, local)
	if name != tt.Name || len(skipped) != 0 {
		t.Fatalf("nom %q, ignorés %v", name, skipped)
	}
}

func TestReuseRenamedFiles(t *testing.T) {
	parent := isolate(t)
	a, b := randBytes(1, 1<<20), randBytes(2, 1<<20+7)
	cd := mkRelease(t, parent, "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": a, "Fictive.Show.S01E02.mkv": b})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Ep1.mkv": a, "Sub/Ep2.mkv": b})
	raw, local, ok := reuseRun(t, cd, ld)
	if !ok {
		t.Fatal("fichiers renommés de tailles distinctes : reprise refusée")
	}
	tt, err := torrent.Parse(raw)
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
	if name, skipped := reuseDiff(raw, local); name != "" || len(skipped) != 0 {
		t.Fatalf("nom %q, ignorés %v", name, skipped)
	}
}

func TestReuseExtraAnnexIgnored(t *testing.T) {
	parent := isolate(t)
	files := map[string][]byte{"Fictive.Show.S01E01.mkv": randBytes(1, 1<<20), "Fictive.Show.S01E02.mkv": randBytes(2, 1<<20+7)}
	cd := mkRelease(t, parent, "Fictive.Show.2011.S01.1080p-D3X", files)
	withNfo := map[string][]byte{"Fictive.Show.S01E01.mkv": files["Fictive.Show.S01E01.mkv"], "Fictive.Show.S01E02.mkv": files["Fictive.Show.S01E02.mkv"], "Fictive.Show.S01.nfo": []byte("fait main")}
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", withNfo)
	raw, local, ok := reuseRun(t, cd, ld)
	if !ok {
		t.Fatal("un .nfo en plus : reprise refusée")
	}
	tt, err := torrent.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(tt.Files) != 2 {
		t.Fatalf("le .nfo ne doit pas être dans le .torrent : %+v", tt.Files)
	}
	_, skipped := reuseDiff(raw, local)
	if len(skipped) != 1 || skipped[0] != "Fictive.Show.S01.nfo" {
		t.Fatalf("ignorés %v", skipped)
	}
}

func TestReuseExtraBigFileRefused(t *testing.T) {
	parent := isolate(t)
	files := map[string][]byte{"Fictive.Show.S01E01.mkv": randBytes(1, 1<<20)}
	cd := mkRelease(t, parent, "Fictive.Show.S01.1080p-D3X", files)
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": files["Fictive.Show.S01E01.mkv"], "Fictive.Show.S01E02.mkv": randBytes(2, 1<<20)})
	if _, _, ok := reuseRun(t, cd, ld); ok {
		t.Fatal("un .mkv en plus : pas de reprise")
	}
}

func TestReuseSameSizeSwapped(t *testing.T) {
	parent := isolate(t)
	x, y := randBytes(1, 3<<20), randBytes(2, 3<<20)
	cd := mkRelease(t, parent, "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": x, "Fictive.Show.S01E02.mkv": y})
	ld := mkRelease(t, parent+"/local", "Fictive.Show.S01.1080p-D3X", map[string][]byte{"Fictive.Show.S01E01.mkv": y, "Fictive.Show.S01E02.mkv": x})
	raw, _, ok := reuseRun(t, cd, ld)
	if !ok {
		return
	}
	tt, err := torrent.Parse(raw)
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

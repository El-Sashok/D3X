package publish

import (
	"context"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/links"
	"github.com/V3x0rV3x/D3X/internal/maketorrent"
	"github.com/V3x0rV3x/D3X/internal/pathmap"
	"github.com/V3x0rV3x/D3X/internal/qbit"
)

// renamedRelease : une release locale « Fictive.Doc.S01… » et le .torrent
// repris d'un client qui l'appelle « Fictive.Doc.2019.S01… ».
func renamedRelease(t *testing.T, nfo bool) (parent string, p *maketorrent.Plan, raw []byte) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("AppData", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("HOME", tmp)
	parent = filepath.Join(tmp, "Releases")
	dir := filepath.Join(parent, "Fictive.Doc.S01.1080p-D3X")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 300000)
	rand.New(rand.NewSource(3)).Read(data)
	if err := os.WriteFile(filepath.Join(dir, "Fictive.Doc.S01E01.mkv"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	p = scan(t, dir)
	q := *p
	q.Name = "Fictive.Doc.2019.S01.1080p-D3X"
	q.Files = []maketorrent.Entry{{Rel: "Fictive.Doc.2019.S01E01.mkv", Abs: p.Files[0].Abs, Size: p.Files[0].Size}}
	raw = fakeTorrent(t, &q, 1<<15)
	if nfo {
		if err := os.WriteFile(filepath.Join(dir, "Fictive.Doc.S01.nfo"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		p = scan(t, dir)
	}
	return parent, p, raw
}

func seedFixture(t *testing.T, p *maketorrent.Plan, parent string) (*Manager, *Job, crossseed.Target, *fakeClient) {
	t.Helper()
	fc := newFakeClient(t)
	q, err := client.New(client.Options{URL: fc.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	tg := crossseed.Target{ID: "c1", Name: "qBittorrent", Client: q}
	clients := envOf(newFakeSite(t), tg)
	m := New(clients, crossseed.New(clients), "test")
	return m, &Job{ID: "j1", plan: p, ClientDir: parent, Client: "c1", Reused: true}, tg, fc
}

func TestSeedReusedRenamed(t *testing.T) {
	parent, p, raw := renamedRelease(t, false)
	m, j, tg, fc := seedFixture(t, p, parent)
	if err := m.seed(context.Background(), j, tg, config.Defaults(), "pub:j1", "id1", raw); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.list) != 1 || fc.added["savepath"] != parent {
		t.Fatalf("ajout au client : %v (%d torrents)", fc.added, len(fc.list))
	}
	want := "Fictive.Doc.2019.S01.1080p-D3X/Fictive.Doc.2019.S01E01.mkv -> Fictive.Doc.S01.1080p-D3X/Fictive.Doc.S01E01.mkv"
	if len(fc.renames) != 1 || fc.renames[0] != want {
		t.Fatalf("renommages : %v", fc.renames)
	}
	if j.SeedVia != "copy" || j.PlaceNote == "" {
		t.Fatalf("via %q, note %q", j.SeedVia, j.PlaceNote)
	}
}

func TestSeedReusedSamePaths(t *testing.T) {
	parent, p, _ := renamedRelease(t, true)
	q := *p
	q.Files = []maketorrent.Entry{p.Files[0]}
	raw := fakeTorrent(t, &q, 1<<15)
	m, j, tg, fc := seedFixture(t, p, parent)
	if err := m.seed(context.Background(), j, tg, config.Defaults(), "pub:j1", "id1", raw); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.list) != 1 || len(fc.renames) != 0 || fc.added["savepath"] != parent {
		t.Fatalf("ajout %v, renommages %v (%d torrents)", fc.added, fc.renames, len(fc.list))
	}
	if j.SeedVia != "origin" || j.PlaceNote != "" {
		t.Fatalf("via %q, note %q", j.SeedVia, j.PlaceNote)
	}
}

func TestClientSeesReusedRenamed(t *testing.T) {
	parent, p, raw := renamedRelease(t, false)
	m, j, tg, fc := seedFixture(t, p, parent)
	env, _ := m.clients()
	fc.listing = map[string][]string{parent: {filepath.Join(parent, "Fictive.Doc.S01.1080p-D3X")}}
	if err := m.clientSees(context.Background(), env, j, raw); err != nil {
		t.Fatalf("le client voit les chemins locaux : %v", err)
	}
	fc.listing = map[string][]string{parent: {filepath.Join(parent, "Autre")}}
	err := m.clientSees(context.Background(), env, j, raw)
	if err == nil || !strings.Contains(err.Error(), tg.Name) {
		t.Fatalf("le client ne voit rien : %v", err)
	}
}

func TestSeedNotReusedKeepsPath(t *testing.T) {
	parent, p, raw := renamedRelease(t, false)
	m, j, tg, fc := seedFixture(t, p, parent)
	j.Reused = false
	if err := m.seed(context.Background(), j, tg, config.Defaults(), "pub:j1", "id1", raw); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.list) != 1 || len(fc.renames) != 0 || fc.added["savepath"] != parent {
		t.Fatalf("ajout %v, renommages %v (%d torrents)", fc.added, fc.renames, len(fc.list))
	}
	if j.SeedVia != "origin" || j.PlaceNote != "" {
		t.Fatalf("via %q, note %q", j.SeedVia, j.PlaceNote)
	}
}

func TestSeedOnCopyLinksChoice(t *testing.T) {
	run := func(t *testing.T, wantLinks bool) (j *Job, fc *fakeClient, parent, liens string) {
		var p *maketorrent.Plan
		var raw []byte
		parent, p, raw = renamedRelease(t, false)
		liens = linksDir(t, parent)
		fc = newFakeClient(t)
		q, err := client.New(client.Options{URL: fc.srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		tg := crossseed.Target{ID: "c1", Name: "qBittorrent", Client: q, LinksDir: liens}
		clients := linksEnv(newFakeSite(t), tg)
		eng := crossseed.New(clients)
		eng.SetLinker(realLinker)
		m := New(clients, eng, "test")
		j = &Job{ID: "j1", plan: p, ClientDir: parent, Client: "c1", Links: wantLinks, LinksDir: liens, Reused: true}
		cfg := config.Defaults()
		cfg.Links = config.Links{On: true, Publish: true}
		if err := m.seed(context.Background(), j, tg, cfg, "pub:j1", "id1", raw); err != nil {
			t.Fatal(err)
		}
		return j, fc, parent, liens
	}
	t.Run("liens demandés", func(t *testing.T) {
		j, fc, _, liens := run(t, true)
		fc.mu.Lock()
		defer fc.mu.Unlock()
		if j.SeedVia != "links" || fc.added["savepath"] != liens || len(fc.renames) != 0 {
			t.Fatalf("via %q, ajout %v, renommages %v", j.SeedVia, fc.added, fc.renames)
		}
		lk, err := os.Stat(filepath.Join(liens, "Fictive.Doc.2019.S01.1080p-D3X", "Fictive.Doc.2019.S01E01.mkv"))
		if err != nil {
			t.Fatalf("lien attendu : %v", err)
		}
		if orig, _ := os.Stat(filepath.Join(filepath.Dir(liens), "Releases", "Fictive.Doc.S01.1080p-D3X", "Fictive.Doc.S01E01.mkv")); !os.SameFile(lk, orig) {
			t.Fatal("le lien n'est pas la même donnée que l'original")
		}
	})
	t.Run("liens non demandés", func(t *testing.T) {
		j, fc, parent, liens := run(t, false)
		fc.mu.Lock()
		defer fc.mu.Unlock()
		if j.SeedVia != "copy" || fc.added["savepath"] != parent || len(fc.renames) != 1 {
			t.Fatalf("via %q, ajout %v, renommages %v", j.SeedVia, fc.added, fc.renames)
		}
		if ents, _ := os.ReadDir(liens); len(ents) != 0 {
			t.Fatalf("dossier de liens non vide : %v", ents)
		}
	})
}

func TestSeedOnCopyNoLinkerNote(t *testing.T) {
	parent, p, raw := renamedRelease(t, false)
	m, j, tg, fc := seedFixture(t, p, parent)
	j.Links, j.LinksDir = true, "/Liens"
	if err := m.seed(context.Background(), j, tg, config.Defaults(), "pub:j1", "id1", raw); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if j.Links || !strings.HasPrefix(j.LinksNote, "liens impossibles : ") || j.SeedVia != "copy" || len(fc.renames) != 1 {
		t.Fatalf("liens %v, note %q, via %q, renommages %v", j.Links, j.LinksNote, j.SeedVia, fc.renames)
	}
}

// noRename : un client qui ne sait pas renommer les fichiers d'un torrent.
type noRename struct{ client.Client }

func (noRename) CanRename() bool { return false }

func TestReusePlacementCheckedBeforeUpload(t *testing.T) {
	parent, p, raw := renamedRelease(t, false)
	fc := newFakeClient(t)
	q, err := client.New(client.Options{URL: fc.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	fc.listing = map[string][]string{parent: {filepath.Join(parent, "Fictive.Doc.S01.1080p-D3X")}}
	tg := crossseed.Target{ID: "c1", Name: "Fictif", Client: noRename{q}}
	site := newFakeSite(t)
	clients := envOf(site, tg)
	m := New(clients, crossseed.New(clients), "test")
	j := &Job{ID: "j1", Name: p.Name, plan: p, ClientDir: parent, Client: "c1", Reused: true, State: StReady, raw: raw}
	m.jobs[j.ID] = j
	env, _ := m.clients()
	err = m.clientSees(context.Background(), env, j, raw)
	if err == nil || !strings.Contains(err.Error(), "Fictif") || !strings.Contains(err.Error(), "renommer") {
		t.Fatalf("le client ne peut pas poser ce .torrent : %v", err)
	}
	if err := m.PublishCtx(context.Background(), j.ID, map[string]string{"categoryId": "11"}); err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State != StPublishing })
	if g, _ := m.Get(j.ID); g.State != StReady || g.Error == "" || site.uploaded != nil {
		t.Fatalf("état %s, erreur %q, envoyé %d octets : rien ne doit partir", g.State, g.Error, len(site.uploaded))
	}
}

func TestPlaceableSameRootRenamedFile(t *testing.T) {
	parent, p, _ := renamedRelease(t, false)
	q := *p
	q.Files = []maketorrent.Entry{{Rel: "Fictive.Doc.2019.S01E01.mkv", Abs: p.Files[0].Abs, Size: p.Files[0].Size}}
	raw := fakeTorrent(t, &q, 1<<15)
	m, j, tg, fc := seedFixture(t, p, parent)
	fc.list["aa11"] = &fakeEnt{Torrent: qbit.Torrent{Hash: "aa11", Name: p.Name, State: "stoppedUP", Progress: 1, Size: p.Total, TotalSize: p.Total, ContentPath: filepath.Join(parent, p.Name), SavePath: parent}}
	fc.listing = map[string][]string{parent: {filepath.Join(parent, p.Name)}}
	env, _ := m.clients()
	if err := m.clientSees(context.Background(), env, j, raw); err != nil {
		t.Fatalf("le torrent du client qui seede le dossier ne doit pas bloquer le renommage : %v", err)
	}
	if err := m.seed(context.Background(), j, tg, config.Defaults(), "pub:j1", "id1", raw); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.renames) != 1 || j.SeedVia != "copy" {
		t.Fatalf("renommages %v, via %q", fc.renames, j.SeedVia)
	}
}

func TestSeedOnCopyLinksSkipOriginCheck(t *testing.T) {
	parent, p, raw := renamedRelease(t, false)
	liens := linksDir(t, parent)
	fc := newFakeClient(t)
	fc.listing = map[string][]string{parent: {filepath.Join(parent, "Autre")}}
	q, err := client.New(client.Options{URL: fc.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	tg := crossseed.Target{ID: "c1", Name: "qBittorrent", Client: q, LinksDir: liens}
	clients := linksEnv(newFakeSite(t), tg)
	eng := crossseed.New(clients)
	eng.SetLinker(realLinker)
	m := New(clients, eng, "test")
	cfg := config.Defaults()
	cfg.Links = config.Links{On: true, Publish: true}
	j := &Job{ID: "j1", plan: p, ClientDir: parent, Client: "c1", Links: true, LinksDir: liens, Reused: true}
	if err := m.seed(context.Background(), j, tg, cfg, "pub:j1", "id1", raw); err != nil {
		t.Fatalf("le client lit le dossier de liens, pas l'origine : %v", err)
	}
	if j.SeedVia != "links" {
		t.Fatalf("via %q, note %q", j.SeedVia, j.LinksNote)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if fc.added["savepath"] != liens {
		t.Fatalf("ajout %v", fc.added)
	}
}

func TestPlaceableLinksNeedsFallbackOrProbe(t *testing.T) {
	failing := func(context.Context, []pathmap.Rule, string, []links.Pair, bool) error {
		return errors.New("lien impossible : cross-device")
	}
	run := func(t *testing.T, link crossseed.Linker, rename bool) (error, string) {
		parent, p, raw := renamedRelease(t, false)
		liens := linksDir(t, parent)
		fc := newFakeClient(t)
		fc.listing = map[string][]string{parent: {filepath.Join(parent, p.Name)}}
		q, err := client.New(client.Options{URL: fc.srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		var c client.Client = q
		if !rename {
			c = noRename{q}
		}
		tg := crossseed.Target{ID: "c1", Name: "Fictif", Client: c, LinksDir: liens}
		clients := linksEnv(newFakeSite(t), tg)
		eng := crossseed.New(clients)
		eng.SetLinker(link)
		m := New(clients, eng, "test")
		cfg := config.Defaults()
		cfg.Links = config.Links{On: true, Publish: true}
		tt, local := renamedOf(p, raw)
		return m.placeable(context.Background(), tg, cfg, tt, parent, crossseed.ClientJoin(parent, p.Name), local, true), liens
	}
	t.Run("liens impossibles, client sans renommage", func(t *testing.T) {
		err, _ := run(t, failing, false)
		if err == nil || !strings.Contains(err.Error(), "rien n'est envoyé") {
			t.Fatalf("le seed échouerait après l'envoi : %v", err)
		}
	})
	t.Run("liens impossibles, repli par renommage", func(t *testing.T) {
		if err, _ := run(t, failing, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("liens possibles, client sans renommage", func(t *testing.T) {
		err, liens := run(t, realLinker, false)
		if err != nil {
			t.Fatal(err)
		}
		if ents, _ := os.ReadDir(liens); len(ents) != 0 {
			t.Fatalf("l'essai a laissé %v dans le dossier de liens", ents)
		}
	})
}

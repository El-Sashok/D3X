package publish

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/maketorrent"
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
	return m, &Job{ID: "j1", plan: p, ClientDir: parent, Client: "c1"}, tg, fc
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

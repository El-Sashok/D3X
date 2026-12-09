package publish

import (
	"context"
	"math/rand"
	"os"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/maketorrent"
	"github.com/V3x0rV3x/D3X/internal/source"
)

func clientOnlyJob(t *testing.T, reuseSetting bool, build func(t *testing.T, p *maketorrent.Plan) []byte) *Job {
	t.Helper()
	_, dir := release(t)
	p := scan(t, dir)
	targets := []crossseed.Target{{ID: "c1", Name: "qBittorrent", Client: clientOf(t, p, build(t, p), nil)}}
	clients := envWith(newFakeSite(t), func(c *config.Config) { c.ReuseClientTorrent = reuseSetting }, targets...)
	m := New(clients, crossseed.New(clients), "test")
	j, err := m.StartClient(context.Background(), source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady || g.State == StError })
	g, _ := m.Get(j.ID)
	return g
}

func TestStartClientReusesWhateverTheSetting(t *testing.T) {
	j := clientOnlyJob(t, false, clientTorrent)
	if j.State != StReady || !j.Reused {
		t.Fatalf("état %s, reused %v, erreur %q", j.State, j.Reused, j.Error)
	}
}

func TestStartClientNeverHashes(t *testing.T) {
	j := clientOnlyJob(t, true, func(t *testing.T, p *maketorrent.Plan) []byte {
		raw := clientTorrent(t, p)
		other := make([]byte, p.Files[0].Size+1)
		rand.New(rand.NewSource(3)).Read(other)
		if err := os.WriteFile(p.Files[0].Abs, other, 0o644); err != nil {
			t.Fatal(err)
		}
		return raw
	})
	if j.State != StError || !j.NoClientTorrent || j.Reused || j.Hashed != 0 {
		t.Fatalf("état %s, noClientTorrent %v, reused %v, haché %d", j.State, j.NoClientTorrent, j.Reused, j.Hashed)
	}
}

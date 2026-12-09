package publish

import (
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/source"
)

// Une release publiée en attente de validation n'est plus publiable : le
// serveur refuse un second envoi, que la page le propose ou non.
func TestPublishRefusedForOwnPublication(t *testing.T) {
	_, dir := release(t)
	fc := newFakeClient(t)
	site := newFakeSite(t)
	site.pending = true
	q, _ := client.New(client.Options{URL: fc.srv.URL})
	clients := envOf(site, crossseed.Target{ID: "c1", Name: "qBittorrent", Client: q})
	m := New(clients, crossseed.New(clients), "test")
	fields := map[string]string{"categoryId": "11", "releaseName": "Film.2024.1080p.WEB.H264-D3X"}

	j, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady })
	if err := m.Publish(j.ID, fields); err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StDone })

	again, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(again.ID); return g.State == StReady })
	err = m.Publish(again.ID, fields)
	if err == nil || !strings.Contains(err.Error(), "a déjà publié") {
		t.Fatalf("second envoi accepté ou erreur inattendue : %v", err)
	}
	if g, _ := m.Get(again.ID); g.State != StReady {
		t.Fatalf("état %s, attendu prêt", g.State)
	}
}

// L'envoi d'une release dure : tant qu'il n'est pas fini, D3X ne connaît pas la
// fiche, mais une seconde publication des mêmes fichiers est déjà refusée.
func TestNoDoublePublishWhileUploading(t *testing.T) {
	_, dir := release(t)
	fc := newFakeClient(t)
	site := newFakeSite(t)
	site.gate = make(chan struct{})
	q, _ := client.New(client.Options{URL: fc.srv.URL})
	clients := envOf(site, crossseed.Target{ID: "c1", Name: "qBittorrent", Client: q})
	m := New(clients, crossseed.New(clients), "test")
	fields := map[string]string{"categoryId": "11", "releaseName": "Film.2024.1080p.WEB.H264-D3X"}

	j, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StReady })
	again, err := m.Start(source.Local{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { g, _ := m.Get(again.ID); return g.State == StReady })
	if err := m.Publish(j.ID, fields); err != nil {
		t.Fatal(err)
	}
	err = m.Publish(again.ID, fields)
	if err == nil || !strings.Contains(err.Error(), "en cours d'envoi") {
		t.Fatalf("second envoi accepté ou erreur inattendue : %v", err)
	}
	if g, _ := m.Get(again.ID); g.State != StReady {
		t.Fatalf("état %s, attendu prêt", g.State)
	}
	close(site.gate)
	wait(t, func() bool { g, _ := m.Get(j.ID); return g.State == StDone })
}

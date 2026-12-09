package publish

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/maketorrent"
	"github.com/V3x0rV3x/D3X/internal/source"
)

func TestDuplicate(t *testing.T) {
	_, dir := release(t)
	plan, err := maketorrent.Scan(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		result map[string]interface{}
		status int
		kind   string
		fails  bool
	}{
		{name: "exact", result: map[string]interface{}{"key": "0", "match": map[string]interface{}{"kind": "exact", "id": "f1", "name": "Film"}}, kind: "exact"},
		{name: "retirée", result: map[string]interface{}{"key": "0", "removed": map[string]interface{}{"name": "Film"}}},
		{name: "aucune", result: map[string]interface{}{"key": "0", "match": nil}},
		{name: "site en panne", status: http.StatusInternalServerError, fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var asked string
			site := &fakeSite{}
			site.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/d3x/match" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var in struct {
					Items []struct{ ContentHash string }
				}
				json.NewDecoder(r.Body).Decode(&in)
				if len(in.Items) == 1 {
					asked = in.Items[0].ContentHash
				}
				if c.status != 0 {
					w.WriteHeader(c.status)
					return
				}
				json.NewEncoder(w).Encode(map[string]interface{}{"results": []interface{}{c.result}})
			}))
			t.Cleanup(site.srv.Close)
			m := New(envOf(site), crossseed.New(envOf(site)), "test")

			d, err := m.Duplicate(context.Background(), source.Local{}, dir)
			if (err != nil) != c.fails {
				t.Fatalf("erreur %v", err)
			}
			var se *SearchError
			if c.fails && !errors.As(err, &se) {
				t.Fatalf("la recherche sans réponse doit être une *SearchError : %T", err)
			}
			if got := ""; d != nil {
				got = d.Kind
				if got != c.kind {
					t.Fatalf("doublon %+v, attendu %q", d, c.kind)
				}
			} else if c.kind != "" {
				t.Fatalf("aucun doublon, attendu %q", c.kind)
			}
			if asked != plan.ContentHash {
				t.Fatalf("signature envoyée %q, attendue %q", asked, plan.ContentHash)
			}
			m.mu.Lock()
			n := len(m.jobs)
			m.mu.Unlock()
			if n != 0 {
				t.Fatalf("%d publications créées, attendu aucune", n)
			}
		})
	}
}

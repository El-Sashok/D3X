package crossseed

import (
	"testing"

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

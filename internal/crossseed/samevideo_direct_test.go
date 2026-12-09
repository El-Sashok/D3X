package crossseed

import (
	"testing"
)

// Une intégrale et une saison seule (liens physiques des mêmes épisodes,
// rangée là où la fiche tombe) correspondent à la même fiche : la ligne a les
// deux copies, l'intégrale en premier. La saison reçoit la fiche telle quelle,
// sans renommage, au lieu que l'emplacement qu'elle occupe bloque l'intégrale.
func TestSameVideoPicksDirectCopy(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	const ep = int64(300_000_000)
	complete := mkTorrent("Serie.Integrale", map[string]int64{"Saison.1/e1.mkv": ep, "Saison.1/e2.mkv": ep + 1, "Saison.2/e1.mkv": ep + 2}, tr, "AUTRE")
	season := mkTorrent("Serie.S01", map[string]int64{"e1.mkv": ep, "e2.mkv": ep + 1}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.S01", map[string]int64{"e1.mkv": ep, "e2.mkv": ep + 1}, v3xTr, "")
	disk := map[string]int64{
		"/data/autre/Serie.Integrale/Saison.1/e1.mkv": ep, "/data/autre/Serie.Integrale/Saison.1/e2.mkv": ep + 1, "/data/autre/Serie.Integrale/Saison.2/e1.mkv": ep + 2,
		"/data/autre/Serie.S01/e1.mkv": ep, "/data/autre/Serie.S01/e2.mkv": ep + 1,
	}
	e, fq := sameVideoEnv(t, [][]byte{complete, season}, onV3X, []int64{ep + 1, ep + 2}, disk)
	e.mu.Lock()
	if len(e.rows) != 1 {
		e.mu.Unlock()
		t.Fatalf("lignes : %d", len(e.rows))
	}
	var key string
	for _, r := range e.rows {
		key = r.Key
		if len(r.Alts) != 1 {
			e.mu.Unlock()
			t.Fatalf("copies de secours : %d", len(r.Alts))
		}
	}
	e.mu.Unlock()
	if n, err := e.Apply([]string{key}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	waitFor(t, func() bool {
		for _, r := range e.Rows() {
			if r.Key == key && r.Status == StChecking {
				return true
			}
		}
		return false
	})
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if len(fq.renames) != 0 {
		t.Fatalf("renommages : %v", fq.renames)
	}
	if len(fq.adds) != 1 || fq.adds[0]["savepath"] != "/data/autre" {
		t.Fatalf("ajouts : %v", fq.adds)
	}
}

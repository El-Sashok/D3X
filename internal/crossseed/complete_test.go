package crossseed

import (
	"fmt"
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/torrent"
)

// poseImpossible : la ligne « Même vidéo » dont l'ajout ordinaire est refusé
// définitivement.
func poseImpossible(t *testing.T, local, onV3X []byte, video int64, disk map[string]int64, seeders int) (*Engine, *fakeQbit, Row) {
	t.Helper()
	e, fq := sameVideoEnv(t, [][]byte{local}, onV3X, []int64{video}, disk)
	pl, _ := torrent.Parse(local)
	var key string
	e.mu.Lock()
	for _, r := range e.rows {
		if r.Name == pl.Name {
			key = r.Key
			r.Match.Seeders = seeders
		}
	}
	e.mu.Unlock()
	if key == "" {
		t.Fatal("ligne absente")
	}
	if n, err := e.Apply([]string{key}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var got Row
	waitFor(t, func() bool {
		for _, r := range e.Rows() {
			if r.Key == key && r.Status == StSameVideoNo {
				got = r
				return true
			}
		}
		return false
	})
	return e, fq, got
}

func TestCompleteFromV3XMissingEpisode(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.A", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.A", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E03.mkv": 120_000_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.A/E01.mkv": 250_000_000, "/data/autre/Serie.A/E02.mkv": 260_000_000}
	e, fq, r := poseImpossible(t, local, onV3X, 260_000_000, disk, 5)
	if r.CanAdd || r.Complete < 120_000_000 || r.Complete > 123_000_000 {
		t.Fatalf("canAdd %v, à télécharger %d : %q", r.CanAdd, r.Complete, r.Detail)
	}
	if n, err := e.Apply([]string{r.Key}); err != nil || n != 0 {
		t.Fatalf("ajout ordinaire : %d %v", n, err)
	}
	if n, err := e.ApplyComplete([]string{r.Key}); err != nil || n != 1 {
		t.Fatalf("compléter : %d %v", n, err)
	}
	pv, _ := torrent.Parse(onV3X)
	h := strings.ToLower(pv.InfoHash)
	waitFor(t, func() bool { st, ok := e.WatchOf(h); return ok && st.Status == StSeeding })
	st, _ := e.WatchOf(h)
	if want := 1 - float64(r.Complete)/float64(pv.Total); !strings.Contains(st.Detail, "vérifié à "+pct(want)+" : les petits fichiers manquants se téléchargent") {
		t.Fatalf("%q, voulu une vérification à %s", st.Detail, pct(want))
	}
	fq.mu.Lock()
	defer fq.mu.Unlock()
	ft := fq.list[h]
	if ft == nil || ft.SavePath != "/data/autre" || ft.Progress >= 1 {
		t.Fatalf("ajout : %+v", ft)
	}
	if len(fq.renames) != 0 || len(fq.disk) != 2 {
		t.Fatalf("rien ne devait bouger : renommages %v, disque %v", fq.renames, fq.disk)
	}
}

func TestCompleteFromV3XDifferentEpisode(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.B", map[string]int64{"E01.mkv": 250_000_000, "E02.autre.mkv": 255_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.B", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.B/E01.mkv": 250_000_000, "/data/autre/Serie.B/E02.autre.mkv": 255_000_000}
	e, fq, r := poseImpossible(t, local, onV3X, 255_000_000, disk, 5)
	if r.Complete < 260_000_000 {
		t.Fatalf("à télécharger %d : %q", r.Complete, r.Detail)
	}
	if n, err := e.ApplyComplete([]string{r.Key}); err != nil || n != 1 {
		t.Fatalf("compléter : %d %v", n, err)
	}
	pv, _ := torrent.Parse(onV3X)
	h := strings.ToLower(pv.InfoHash)
	waitFor(t, func() bool { st, ok := e.WatchOf(h); return ok && st.Status == StSeeding })
	fq.mu.Lock()
	defer fq.mu.Unlock()
	ft := fq.list[h]
	if ft == nil || ft.SavePath != "/data/autre" {
		t.Fatalf("ajout : %+v", ft)
	}
	got := fmt.Sprint(fq.namesOf(h, ft.raw))
	if !strings.Contains(got, "Serie.B/E02.mkv") || strings.Contains(got, "autre") {
		t.Fatalf("noms de la fiche : %s", got)
	}
	if len(fq.renames) != 0 || fq.disk["/data/autre/Serie.B/E02.autre.mkv"] != 255_000_000 {
		t.Fatalf("la copie ne doit pas être touchée : %v", fq.renames)
	}
}

func TestCompleteFromV3XNeedsSeeder(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.C", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.C", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E03.mkv": 120_000_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.C/E01.mkv": 250_000_000, "/data/autre/Serie.C/E02.mkv": 260_000_000}
	e, fq, r := poseImpossible(t, local, onV3X, 260_000_000, disk, 0)
	if r.Complete != 0 || !strings.Contains(r.Detail, "aucun seeder sur V3X pour télécharger ce qui manque") {
		t.Fatalf("à télécharger %d : %q", r.Complete, r.Detail)
	}
	if n, err := e.ApplyComplete([]string{r.Key}); err != nil || n != 0 {
		t.Fatalf("compléter : %d %v", n, err)
	}
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if len(fq.list) != 1 {
		t.Fatalf("%d torrents dans le client", len(fq.list))
	}
}

func TestCompleteNotAutomatic(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.D", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.D", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E03.mkv": 120_000_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.D/E01.mkv": 250_000_000, "/data/autre/Serie.D/E02.mkv": 260_000_000}
	e, fq, r := poseImpossible(t, local, onV3X, 260_000_000, disk, 5)
	if r.Complete == 0 {
		t.Fatal("la ligne devrait être éligible")
	}
	if n, err := e.Apply([]string{r.Key}); err != nil || n != 0 {
		t.Fatalf("ajout ordinaire : %d %v", n, err)
	}
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if len(fq.list) != 1 {
		t.Fatalf("%d torrents dans le client", len(fq.list))
	}
}

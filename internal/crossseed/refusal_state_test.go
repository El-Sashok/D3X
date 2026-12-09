package crossseed

import (
	"testing"
)

func rescanRow(t *testing.T, e *Engine, key string) Row {
	t.Helper()
	if err := e.StartScan(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !e.Scanning() })
	for _, r := range e.Rows() {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("ligne %q absente", key)
	return Row{}
}

func TestFinalRefusalSurvivesRescan(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.S", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.S", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E03.mkv": 120_000_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.S/E01.mkv": 250_000_000, "/data/autre/Serie.S/E02.mkv": 260_000_000}
	e, _, r := poseImpossible(t, local, onV3X, 260_000_000, disk, 5)

	same := func(label string, got Row) {
		t.Helper()
		if got.Status != StSameVideoNo || got.CanAdd || got.Detail != r.Detail || got.Complete != r.Complete {
			t.Fatalf("%s : %s, canAdd %v, %d : %q", label, got.Status, got.CanAdd, got.Complete, got.Detail)
		}
	}
	same("nouvelle analyse", rescanRow(t, e, r.Key))
	again := New(e.clients)
	same("après redémarrage", rescanRow(t, again, r.Key))

	again.mu.Lock()
	again.refused[r.Key].ID = "autre-fiche"
	again.mu.Unlock()
	if got := rescanRow(t, again, r.Key); got.Status != StSameVideo || !got.CanAdd || got.Complete != 0 || got.Detail == r.Detail {
		t.Fatalf("fiche changée : %s, canAdd %v, %d : %q", got.Status, got.CanAdd, got.Complete, got.Detail)
	}
	if third := New(again.clients); rescanRow(t, third, r.Key).Status != StSameVideo {
		t.Fatal("un refus oublié ne doit pas revenir au redémarrage")
	}
}

func TestRetryableRefusalSurvivesRescan(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Ma.Copie", map[string]int64{"copie.mkv": 320_000_000}, tr, "AUTRE")
	onV3X := mkTorrent("Film.Z", map[string]int64{"Film.Z.mkv": 320_000_000}, v3xTr, "")
	occupant := mkTorrent("Film.Z", map[string]int64{"autre.mkv": 7_000_000}, tr, "AUTRE")
	e, r := refusedRow(t, local, onV3X, 320_000_000, map[string]int64{"/data/autre/Ma.Copie/copie.mkv": 320_000_000}, occupant)
	if !r.Refused {
		t.Fatalf("%s : %q", r.Status, r.Detail)
	}
	for label, eng := range map[string]*Engine{"nouvelle analyse": e, "redémarrage": New(e.clients)} {
		if got := rescanRow(t, eng, r.Key); got.Status != StSameVideo || !got.Refused || !got.CanAdd || got.Detail != r.Detail {
			t.Fatalf("%s : %s, refused %v : %q", label, got.Status, got.Refused, got.Detail)
		}
	}
}

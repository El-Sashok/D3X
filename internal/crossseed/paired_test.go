package crossseed

import (
	"strings"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/torrent"
)

// Un fichier de ta copie apparié par sa taille seule, dont aucun morceau ne
// sera vérifié (tous ceux qui le touchent sont à télécharger pour un fichier
// manquant voisin), serait réécrit par le client sans qu'on sache s'il a le
// même contenu : il compte comme manquant, et la fiche ne se pose pas dessus.
func TestNoWriteIntoPairedFiles(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.Z", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E02.nfo": 4_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.Z", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E02.nfo": 4_000, "E02.srt": 3_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.Z/E01.mkv": 250_000_000, "/data/autre/Serie.Z/E02.mkv": 260_000_000, "/data/autre/Serie.Z/E02.nfo": 4_000}
	e, fq := sameVideoEnv(t, [][]byte{local}, onV3X, []int64{260_000_000}, disk)
	var key string
	e.mu.Lock()
	for _, r := range e.rows {
		key = r.Key
	}
	e.mu.Unlock()
	if n, err := e.Apply([]string{key}); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var got Row
	waitFor(t, func() bool {
		for _, r := range e.Rows() {
			if r.Key == key && r.Status != StQueued {
				got = r
				return true
			}
		}
		return false
	})
	if got.Status != StSameVideoNo || !strings.Contains(got.Detail, "E02.nfo » existe déjà dans ta copie") {
		t.Fatalf("%s : %q", got.Status, got.Detail)
	}
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if len(fq.list) != 1 {
		t.Fatalf("%d torrents dans le client", len(fq.list))
	}
}

func TestPairedFileKeptWhenAPieceVerifiesIt(t *testing.T) {
	files := []torrent.File{{Index: 0, Path: "a.mkv", Size: 5 << 20, Offset: 0}, {Index: 1, Path: "a.nfo", Size: 4000, Offset: 5 << 20}, {Index: 2, Path: "a.srt", Size: 3000, Offset: 5<<20 + 4000}}
	tt := &torrent.Torrent{Files: files, PieceLength: 1 << 20, Total: 5<<20 + 7000}
	pairs := []client.Rename{{Index: 0, From: "a.mkv", To: "a.mkv"}, {Index: 1, From: "a.nfo", To: "a.nfo"}}
	kept, missing := guardPaired(tt, pairs, files[2:])
	if len(kept) != 1 || kept[0].From != "a.mkv" || len(missing) != 2 || missing[1].Path != "a.nfo" {
		t.Fatalf("appariés %v, manquants %v", kept, missing)
	}
	if kept, missing = guardPaired(tt, pairs[:1], files[2:]); len(kept) != 1 || len(missing) != 1 {
		t.Fatalf("la vidéo vérifiée par ses autres morceaux doit rester : %v %v", kept, missing)
	}
}

func TestNoWriteIntoPairedFilesComplete(t *testing.T) {
	const tr = "https://autre.invalid/announce"
	const v3xTr = "https://announce.v3x.club/pk/announce"
	local := mkTorrent("Serie.Y", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E02.nfo": 4_000}, tr, "AUTRE")
	onV3X := mkTorrent("Serie.Y", map[string]int64{"E01.mkv": 250_000_000, "E02.mkv": 260_000_000, "E02.nfo": 4_000, "E03.mkv": 120_000_000}, v3xTr, "")
	disk := map[string]int64{"/data/autre/Serie.Y/E01.mkv": 250_000_000, "/data/autre/Serie.Y/E02.mkv": 260_000_000, "/data/autre/Serie.Y/E02.nfo": 4_000}
	_, _, r := poseImpossible(t, local, onV3X, 260_000_000, disk, 5)
	if r.Complete != 0 || !strings.Contains(r.Detail, "Compléter depuis V3X » est impossible") || !strings.Contains(r.Detail, "E02.nfo » existe déjà dans ta copie") {
		t.Fatalf("à télécharger %d : %q", r.Complete, r.Detail)
	}
}

package crossseed

import (
	"reflect"
	"testing"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/pathmap"
)

func parentOf(p string) string {
	for i := len(p) - 1; i > 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return ""
}

// Un torrent seede une release si son contenu est exactement ce dossier ou ce
// fichier seul, tel que le client le voit (correspondance de dossiers
// comprise) ; un fichier du dossier, un sous-dossier ou un nom voisin ne
// comptent pas ; le premier client dans l'ordre des listes est rendu.
func TestSeededBy(t *testing.T) {
	pc := Listed{Target: Target{ID: "pc", Name: "PC"}, List: []client.Torrent{
		{ContentPath: "/data/Fictive.Show.S01"},
		{ContentPath: "/data/Fictive.Film.2020.mkv"},
		{ContentPath: "/data/Fictive.Autre.S02/Fictive.Autre.S02E01.mkv"},
		{ContentPath: "/data/Fictive.Voisin.2021.REPACK"},
		{ContentPath: ""},
	}}
	box := Listed{Target: Target{ID: "box", Name: "Seedbox", PathMap: []pathmap.Rule{{From: "/mnt/releases", To: "/home/box/dl"}}}, List: []client.Torrent{
		{ContentPath: "/home/box/dl/Fictive.Show.S01"},
		{ContentPath: "/home/box/dl/Fictive.Album.FLAC/"},
	}}
	paths := []string{
		"/data/Fictive.Show.S01",
		"/data/Fictive.Film.2020.mkv",
		"/data/Fictive.Autre.S02",
		"/data/Fictive.Voisin.2021",
		"/data/Fictive.Absente.2022",
		"/mnt/releases/Fictive.Album.FLAC",
	}
	got := SeededBy([]Listed{pc, box}, paths, parentOf, nil, nil)
	want := map[string]string{
		"/data/Fictive.Show.S01":           "PC",
		"/data/Fictive.Film.2020.mkv":      "PC",
		"/mnt/releases/Fictive.Album.FLAC": "Seedbox",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SeededBy :\n%v\nattendu\n%v", got, want)
	}
	if got := SeededBy(nil, paths, parentOf, nil, nil); len(got) != 0 {
		t.Fatalf("sans client : %v", got)
	}
}

func winParent(p string) string {
	for i := len(p) - 1; i > 0; i-- {
		if p[i] == '\\' {
			return p[:i]
		}
	}
	return ""
}

// SeededBy cherche le torrent là où Publier le cherchera (Place) : sur le PC
// du client et le même lecteur, la règle devinée est refusée (un autre dossier
// aux mêmes noms n'est qu'une autre copie) ; une règle réglée est suivie
// quand même ; un client d'une autre machine garde la règle devinée.
func TestSeededByPlace(t *testing.T) {
	parent := `C:\Serveur\Torrents\.cross-seed\TrackerB`
	path := parent + `\Fictive.Film.A`
	list := []client.Torrent{{ContentPath: `C:\Serveur\Torrents\TrackerA\Fictive.Film.A`}}
	paths := []string{path}
	isLocal := func(h string) bool { return h == "127.0.0.1" }

	guessed := Listed{Target: Target{ID: "q", Name: "PC", Host: "127.0.0.1"}, List: list}
	if got := SeededBy([]Listed{guessed}, paths, winParent, nil, isLocal); len(got) != 0 {
		t.Fatalf("règle devinée sur le même lecteur local : %v", got)
	}
	remote := Listed{Target: Target{ID: "q", Name: "Seedbox", Host: "box"}, List: list}
	if got := SeededBy([]Listed{remote}, paths, winParent, nil, isLocal); got[path] != "Seedbox" {
		t.Fatalf("règle devinée, autre machine : %v", got)
	}
	set := Listed{Target: Target{ID: "q", Name: "PC", Host: "127.0.0.1", PathMap: []pathmap.Rule{{From: parent, To: `C:\Serveur\Torrents\TrackerA`}}}, List: list}
	if got := SeededBy([]Listed{set}, paths, winParent, nil, isLocal); got[path] != "PC" {
		t.Fatalf("règle réglée : %v", got)
	}
}

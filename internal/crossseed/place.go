package crossseed

import (
	"strings"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/pathmap"
)

// Place : où le client t voit le dossier parent. Règle enregistrée, sinon
// devinée d'après les torrents qu'il a déjà dans ce dossier (list), sinon le
// même chemin. votes : torrents du client rangés dans ce dossier. local : le
// client tourne sur la machine des fichiers. Publier et le Lot passent par
// elle : ils cherchent le torrent du client au même endroit.
func Place(t Target, list []client.Torrent, parent string, names []string, local bool) (dir string, guess *pathmap.Rule, votes int) {
	dir = parent
	if pathmap.Covers(parent, t.PathMap) {
		return pathmap.ToClient(parent, t.PathMap), nil, 0
	}
	if len(list) == 0 {
		return dir, nil, 0
	}
	paths := make([]string, 0, len(list))
	for _, x := range list {
		paths = append(paths, x.ContentPath)
	}
	if rule, n := pathmap.SuggestNames(parent, names, paths); n > 0 {
		votes = n
		// Client sur ce PC et même lecteur Windows des deux côtés : il voit ce
		// dossier tel quel, rien à traduire. Un autre dossier du même disque
		// aux mêmes noms n'est qu'une autre copie (cross-seed, Encrypted_Shards
		// 21/11). Un lecteur réseau vu autrement par le client reste deviné.
		if rule.To != "" && !(local && winVolume(parent) != "" && winVolume(parent) == winVolume(rule.To)) {
			guess = &rule
			dir = rule.To
		}
	}
	return dir, guess, votes
}

// winVolume : le lecteur (« c: ») ou le partage (« \\nas\films ») d'un chemin
// Windows, en minuscules ; "" pour un autre chemin.
func winVolume(p string) string {
	if len(p) >= 2 && p[1] == ':' {
		return strings.ToLower(p[:2])
	}
	if strings.HasPrefix(p, `\\`) {
		if parts := strings.SplitN(p[2:], `\`, 3); len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return strings.ToLower(`\\` + parts[0] + `\` + parts[1])
		}
	}
	return ""
}

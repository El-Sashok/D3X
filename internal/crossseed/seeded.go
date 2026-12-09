package crossseed

import (
	"strings"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/names"
)

// SeedsRelease : le client qui voit le dossier parent de la release où dir le
// met a-t-il pour contenu de e la release elle-même (le dossier, ou le fichier
// seul) ? Un sous-dossier n'est pas la release ; un torrent sans racine l'est
// quand son dossier d'enregistrement est la release.
func SeedsRelease(e client.Torrent, dir, name string) bool {
	return client.SamePath(names.FromDisk(e.ContentPath), ClientJoin(dir, name))
}

// SeededBy : pour chaque chemin (vu par D3X) qu'un client seede, le nom du
// premier client, dans l'ordre des listes, dont un torrent a pour contenu
// exactement cette release (dossier ou fichier seul), tel que ce client le
// voit : le dossier traduit comme Publier le fait pour y chercher le torrent
// (Place, avec tout le contenu du dossier : la correspondance réglée, sinon
// devinée d'après ses torrents, sauf sur le même lecteur local). local dit si
// l'hôte d'un client tourne sur la machine des fichiers. Un chemin que
// personne ne seede n'a pas de clé.
func SeededBy(lists []Listed, paths []string, dirOf func(string) string, namesOf func(dir string) []string, local func(host string) bool) map[string]string {
	byDir := map[string][]string{}
	for _, p := range paths {
		if d := dirOf(p); d != "" && d != p {
			byDir[d] = append(byDir[d], baseName(p))
		}
	}
	out := map[string]string{}
	for _, l := range lists {
		byContent := make(map[string][]client.Torrent, len(l.List))
		for _, e := range l.List {
			if strings.TrimSpace(e.ContentPath) == "" {
				continue
			}
			k := strings.ToLower(normPath(names.FromDisk(e.ContentPath)))
			byContent[k] = append(byContent[k], e)
		}
		onBox := local != nil && local(l.Target.Host)
		dirs := map[string]string{}
		for _, p := range paths {
			if out[p] != "" {
				continue
			}
			parent := dirOf(p)
			if parent == "" || parent == p {
				continue
			}
			dir, ok := dirs[parent]
			if !ok {
				names := byDir[parent]
				if namesOf != nil {
					if all := namesOf(parent); len(all) > 0 {
						names = all
					}
				}
				dir, _, _ = Place(l.Target, l.List, parent, names, onBox)
				dirs[parent] = dir
			}
			name := names.FromDisk(baseName(p))
			for _, e := range byContent[strings.ToLower(normPath(ClientJoin(dir, name)))] {
				if SeedsRelease(e, dir, name) {
					out[p] = l.Target.Name
					break
				}
			}
		}
	}
	return out
}

package publish

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/crossseed"
	"github.com/V3x0rV3x/D3X/internal/maketorrent"
	"github.com/V3x0rV3x/D3X/internal/names"
	"github.com/V3x0rV3x/D3X/internal/pathmap"
	"github.com/V3x0rV3x/D3X/internal/source"
	"github.com/V3x0rV3x/D3X/internal/torrent"
)

// reuseClientTimeout borne chaque appel aux clients (liste, export) : un client
// qui ne répond pas ne bloque pas la publication. La relecture du disque n'est
// pas bornée, seule l'annulation du job l'arrête.
var reuseClientTimeout = 20 * time.Second

// planFile : le chemin qu'un fichier du plan aurait dans le .torrent.
func planFile(p *maketorrent.Plan, f maketorrent.Entry) string {
	if p.Single {
		return p.Name
	}
	return p.Name + "/" + f.Rel
}

// localFiles : les fichiers du plan, aux chemins qu'ils auraient dans un
// .torrent fait sur place.
func localFiles(p *maketorrent.Plan) []torrent.File {
	local := make([]torrent.File, len(p.Files))
	for i, f := range p.Files {
		local[i] = torrent.File{Path: planFile(p, f), Size: f.Size, Index: i}
	}
	return local
}

// renamedOf lit le .torrent raw et rend, quand un de ses fichiers n'a pas son
// chemin et sa taille dans le plan p, les fichiers locaux de p. Sinon (ou
// sans plan, ou .torrent illisible) local est nil.
func renamedOf(p *maketorrent.Plan, raw []byte) (t *torrent.Torrent, local []torrent.File) {
	if p == nil {
		return nil, nil
	}
	t, err := torrent.Parse(raw)
	if err != nil {
		return nil, nil
	}
	local = localFiles(p)
	size := make(map[string]int64, len(local))
	for _, f := range local {
		size[f.Path] = f.Size
	}
	for _, f := range t.Files {
		if s, ok := size[f.Path]; !ok || s != f.Size {
			return t, local
		}
	}
	return t, nil
}

// reusable apparie les fichiers du .torrent t à ceux du plan p, sans exiger les
// mêmes noms : files est la liste des fichiers locaux dans l'ordre de t, et
// extra les fichiers du plan laissés hors du .torrent, quel que soit leur
// type ou leur taille. Sans bourrage, aux noms lus tels quels, avec des morceaux de taille raisonnable.
// Sinon, why dit l'écart.
func reusable(p *maketorrent.Plan, t *torrent.Torrent) (files []maketorrent.Entry, extra []maketorrent.Entry, why string) {
	if t.Lossy {
		return nil, nil, "nom ou chemin qui n'est pas de l'UTF-8 valide ou trop long : il ne se réécrirait pas à l'identique"
	}
	if t.FileCount != len(t.Files) {
		return nil, nil, "fichiers de bourrage"
	}
	pl := t.PieceLength
	if pl < maketorrent.MinPieceLength || pl > maketorrent.MaxPieceLength || pl&(pl-1) != 0 || int64(len(t.Pieces)) != 20*((t.Total+pl-1)/pl) {
		return nil, nil, fmt.Sprintf("pièces de %d octets", pl)
	}
	local := localFiles(p)
	byPath := make(map[string]int, len(local))
	for i, f := range local {
		byPath[f.Path] = i
	}
	pairs, missing := crossseed.PairSubset(t.Files, local)
	if len(missing) > 0 {
		return nil, nil, fmt.Sprintf("%d fichiers du .torrent sans équivalent dans ton dossier", len(missing))
	}
	used := make([]bool, len(p.Files))
	files = make([]maketorrent.Entry, len(pairs))
	for i, r := range pairs {
		li := byPath[r.To]
		used[li] = true
		files[i] = p.Files[li]
	}
	for i, f := range p.Files {
		if !used[i] {
			extra = append(extra, f)
		}
	}
	return files, extra, ""
}

// reuseDiff dit ce que le .torrent repris change par rapport au plan : son nom
// racine s'il diffère de celui de la release, et les chemins des fichiers du
// dossier qu'il laisse de côté.
func reuseDiff(raw []byte, p *maketorrent.Plan) (name string, skipped []string) {
	t, err := torrent.Parse(raw)
	if err != nil {
		return "", nil
	}
	if t.Name != p.Name {
		name = t.Name
	}
	_, extra, why := reusable(p, t)
	if why != "" {
		return name, nil
	}
	for _, f := range extra {
		skipped = append(skipped, f.Rel)
	}
	return name, skipped
}

// reusedPlan : le plan du .torrent repris, avec les noms du client et les
// fichiers locaux appariés.
func reusedPlan(p *maketorrent.Plan, t *torrent.Torrent, files []maketorrent.Entry) *maketorrent.Plan {
	q := *p
	q.Name, q.Total = t.Name, t.Total
	q.Single = len(t.Files) == 1 && t.Files[0].Path == t.Name
	q.Files = make([]maketorrent.Entry, len(files))
	for i, f := range files {
		rel := t.Name
		if !q.Single {
			rel = strings.TrimPrefix(t.Files[i].Path, t.Name+"/")
		}
		q.Files[i] = maketorrent.Entry{Rel: rel, Abs: f.Abs, Size: f.Size, ModTime: f.ModTime}
	}
	return &q
}

// sameData relit quelques morceaux de chaque fichier sur la source et les
// compare aux empreintes de t : files est la liste rendue par reusable. Un
// fichier plus petit qu'un morceau n'en contient aucun : on relit alors le
// morceau qui le commence, à cheval sur les fichiers voisins. progress reçoit
// le nombre de morceaux relus et leur total, au début puis après chaque fichier.
func sameData(ctx context.Context, src source.Source, t *torrent.Torrent, files []maketorrent.Entry, progress func(done, total int)) bool {
	count := make([]int, len(t.Files))
	total := 0
	for i, f := range t.Files {
		count[i] = len(t.InnerPieces(f, crossseed.VerifiedPerFile))
		if count[i] == 0 && f.Size > 0 {
			count[i] = 1
		}
		total += count[i]
	}
	progress(0, total)
	done := 0
	for i, f := range t.Files {
		n, err := t.VerifyFile(f, crossseed.VerifiedPerFile, func(off, size int64) ([]byte, error) {
			return src.ReadAt(ctx, files[i].Abs, off, size)
		})
		if err != nil || n < 0 {
			return false
		}
		if f.Size > 0 && len(t.InnerPieces(f, 1)) == 0 {
			ok, err := t.VerifyFirstPiece(i, func(k int, off, size int64) ([]byte, error) {
				return src.ReadAt(ctx, files[k].Abs, off, size)
			})
			if err != nil || !ok {
				return false
			}
		}
		done += count[i]
		progress(done, total)
	}
	return true
}

// cachedReuse rend le .torrent repris gardé pour ce dossier, s'il s'apparie
// toujours à ses fichiers : ses noms ne sont pas ceux du plan.
func cachedReuse(p *maketorrent.Plan) ([]byte, bool) {
	raw, ok := p.ReuseGet()
	if !ok {
		return nil, false
	}
	t, err := torrent.Parse(raw)
	if err != nil {
		return nil, false
	}
	_, _, why := reusable(p, t)
	return raw, why == ""
}

// busyPercent : la part du torrent, en entier, déjà sur le disque ; Progress ne
// compte que les fichiers sélectionnés.
func busyPercent(e client.Torrent) int {
	f := e.Progress
	if e.Size < e.TotalSize {
		f *= float64(e.Size) / float64(e.TotalSize)
	}
	return int(f * 100)
}

// seedsRelease : le client de l, qui voit le dossier parent de la release où
// place le dit, a-t-il pour contenu de e la release elle-même (le dossier, ou
// le fichier seul) ? Un sous-dossier, ou le dossier d'enregistrement d'un
// torrent sans racine, n'est pas la release.
func seedsRelease(e client.Torrent, dir, name string) bool {
	return client.SamePath(names.FromDisk(e.ContentPath), crossseed.ClientJoin(dir, name))
}

// reuseFromClients reprend le .torrent du torrent de tes clients qui seede ce
// dossier (ou ce fichier seul), tel que le client le voit, quel que soit le
// client, le nom ou la taille de ce torrent : il fait foi. Tous ses fichiers
// doivent s'apparier à ceux du plan, les fichiers locaux en plus sont laissés
// hors du .torrent quel que soit leur type ou leur taille, et quelques morceaux
// de chaque fichier doivent se retrouver sur la source. Le premier qui passe
// sert à refaire le .torrent avec ses empreintes et ses noms ; sinon il faut
// hacher. Aucune erreur n'est remontée : ok vaut faux, et le journal dit
// pourquoi, sauf pour un job annulé. Un de ces torrents encore en
// téléchargement ou en vérification arrête tout : busy dit alors quel client et
// où il en est, et rien n'est repris ni haché. progress reçoit le nom du client
// dont le .torrent est relu, puis les morceaux relus et leur total.
func reuseFromClients(ctx context.Context, env *crossseed.Env, src source.Source, p *maketorrent.Plan, createdBy string, progress func(client string, done, total int)) (raw []byte, pieceLength int64, ok bool, busy string) {
	logf := func(format string, a ...any) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			log.Printf("reprise du .torrent de %s : "+format, append([]any{p.Name}, a...)...)
		}
	}
	lctx, lcancel := context.WithTimeout(ctx, reuseClientTimeout)
	lists, down := crossseed.ListAll(lctx, env)
	lcancel()
	for _, d := range down {
		logf("liste de %s illisible : %s", d.Name, d.Error)
	}
	found := false
	try := func(l crossseed.Listed, e client.Torrent, what string) ([]byte, int64, bool) {
		found = true
		ectx, ecancel := context.WithTimeout(ctx, reuseClientTimeout)
		b, err := l.Target.Client.Export(ectx, e.Hash)
		ecancel()
		if err != nil {
			logf("export de %s impossible : %v", what, err)
			return nil, 0, false
		}
		t, err := torrent.Parse(b)
		if err != nil {
			logf(".torrent de %s illisible : %v", what, err)
			return nil, 0, false
		}
		files, extra, why := reusable(p, t)
		if files == nil {
			logf("%s ne correspond pas : %s", what, why)
			return nil, 0, false
		}
		q := reusedPlan(p, t, files)
		if !sameData(ctx, src, t, q.Files, func(done, total int) { progress(l.Target.Name, done, total) }) {
			logf("%s : les données lues ne correspondent pas à ses empreintes", what)
			return nil, 0, false
		}
		out, err := q.Encode(t.PieceLength, t.Pieces, createdBy)
		if err != nil {
			logf("encodage impossible : %v", err)
			return nil, 0, false
		}
		logf("empreintes de %s reprises", what)
		if len(extra) > 0 {
			skipped := make([]string, len(extra))
			for i, f := range extra {
				skipped[i] = f.Rel
			}
			logf("fichiers du dossier laissés hors du .torrent : %s", strings.Join(skipped, ", "))
		}
		return out, t.PieceLength, true
	}
	parent := src.Dir(p.Root)
	var entries []string
	dirs := make([]string, len(lists))
	for i, l := range lists {
		if entries == nil && !pathmap.Covers(parent, l.Target.PathMap) {
			entries = src.Names(ctx, parent)
		}
		dirs[i] = place(l.Target, l.List, parent, entries, onMachine(src, l.Target.Host)).dir
	}
	for i, l := range lists {
		for _, e := range l.List {
			if seedsRelease(e, dirs[i], p.Name) && (e.Progress < 1 || e.Downloading || e.Checking || e.Size < e.TotalSize) {
				logf("le dossier est encore en téléchargement dans %s : arrêt", l.Target.Name)
				return nil, 0, false, fmt.Sprintf("%s télécharge encore ce dossier (%d %%) : attends la fin du téléchargement, puis rouvre la release", l.Target.Name, busyPercent(e))
			}
		}
	}
	for i, l := range lists {
		for _, e := range l.List {
			if !seedsRelease(e, dirs[i], p.Name) {
				continue
			}
			if out, pl, ok := try(l, e, "torrent qui seede ce dossier "+e.Hash); ok {
				return out, pl, true, ""
			}
		}
	}
	if !found {
		logf("aucun torrent de tes clients ne seede ce dossier : hachage complet")
	}
	return nil, 0, false, ""
}

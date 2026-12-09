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
// type ou leur taille. Le .torrent doit être sans bourrage, aux noms lus tels
// quels, avec des morceaux de taille raisonnable.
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

// reuse : le .torrent repris d'un torrent de tes clients, et ce qu'il change
// par rapport au dossier : son nom racine s'il diffère de celui de la release,
// et les chemins des fichiers du dossier qu'il laisse de côté.
type reuse struct {
	Raw         []byte
	PieceLength int64
	Name        string
	Skipped     []string
}

// newReuse : le .torrent raw, lu t, dont reusable a laissé extra de côté.
func newReuse(p *maketorrent.Plan, t *torrent.Torrent, raw []byte, extra []maketorrent.Entry) *reuse {
	r := &reuse{Raw: raw, PieceLength: t.PieceLength}
	if t.Name != p.Name {
		r.Name = t.Name
	}
	for _, f := range extra {
		r.Skipped = append(r.Skipped, f.Rel)
	}
	return r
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

// cachedReuse rend le .torrent repris gardé pour ce dossier et pour ce torrent
// du client, s'il s'apparie toujours aux fichiers du dossier.
func cachedReuse(p *maketorrent.Plan, hash string) *reuse {
	raw, ok := p.ReuseGet(hash)
	if !ok {
		return nil
	}
	t, err := torrent.Parse(raw)
	if err != nil {
		return nil
	}
	_, extra, why := reusable(p, t)
	if why != "" {
		return nil
	}
	return newReuse(p, t, raw, extra)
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

// busyText dit pourquoi le torrent e du client name ne peut pas servir de
// source tant qu'il est en cours ; vide quand il est complet, vérifié et sans
// fichier décoché.
func busyText(name string, e client.Torrent) string {
	switch {
	case e.Checking:
		return name + " vérifie ce dossier : attends la fin de la vérification"
	case e.Downloading:
		return fmt.Sprintf("%s télécharge encore ce dossier (%d %%) : attends la fin du téléchargement", name, busyPercent(e))
	case e.Progress < 1:
		return fmt.Sprintf("le torrent de %s qui seede ce dossier est incomplet (%d %%) et arrêté : termine-le ou retire-le", name, busyPercent(e))
	case e.Size < e.TotalSize:
		return "des fichiers du torrent de " + name + " qui seede ce dossier sont décochés : coche-les et laisse-le finir"
	}
	return ""
}

// seedsRelease : le client de l, qui voit le dossier parent de la release où
// place le dit, a-t-il pour contenu de e la release elle-même (le dossier, ou
// le fichier seul) ? Un sous-dossier n'est pas la release ; un torrent sans
// racine l'est quand son dossier d'enregistrement est la release.
func seedsRelease(e client.Torrent, dir, name string) bool {
	return client.SamePath(names.FromDisk(e.ContentPath), crossseed.ClientJoin(dir, name))
}

// seeder : un torrent d'un de tes clients qui seede la release.
type seeder struct {
	target crossseed.Target
	e      client.Torrent
}

// reuseLogf écrit au journal, sauf pour un job annulé.
func reuseLogf(ctx context.Context, name string) func(format string, a ...any) {
	return func(format string, a ...any) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			log.Printf("reprise du .torrent de %s : "+format, append([]any{name}, a...)...)
		}
	}
}

// seedersOf liste les clients, sans rien exporter, et rend leurs torrents qui
// seedent la release (le dossier ou le fichier seul, tel que le client le voit),
// dans l'ordre des clients. Si l'un d'eux est encore en cours (téléchargement,
// vérification, incomplet, fichiers décochés), busy dit quel client et où il en
// est : rien ne peut alors en être repris.
func seedersOf(ctx context.Context, env *crossseed.Env, src source.Source, p *maketorrent.Plan, logf func(string, ...any)) (list []seeder, busy string) {
	lctx, lcancel := context.WithTimeout(ctx, reuseClientTimeout)
	lists, down := crossseed.ListAll(lctx, env)
	lcancel()
	for _, d := range down {
		logf("liste de %s illisible : %s", d.Name, d.Error)
	}
	parent := src.Dir(p.Root)
	var entries []string
	for _, l := range lists {
		if entries == nil && !pathmap.Covers(parent, l.Target.PathMap) {
			entries = src.Names(ctx, parent)
		}
		dir := place(l.Target, l.List, parent, entries, onMachine(src, l.Target.Host)).dir
		for _, e := range l.List {
			if !seedsRelease(e, dir, p.Name) {
				continue
			}
			list = append(list, seeder{l.Target, e})
			if busy == "" {
				busy = busyText(l.Target.Name, e)
			}
		}
	}
	return list, busy
}

// reuseFromClients reprend le .torrent du torrent de tes clients qui seede ce
// dossier (ou ce fichier seul), tel que le client le voit, quel que soit le
// client, le nom ou la taille de ce torrent : il fait foi. Tous ses fichiers
// doivent s'apparier à ceux du plan, les fichiers locaux en plus sont laissés
// hors du .torrent quel que soit leur type ou leur taille, et quelques morceaux
// de chaque fichier doivent se retrouver sur la source. Le premier qui passe
// sert à refaire le .torrent avec ses empreintes et ses noms, gardé pour ce
// torrent tant qu'il seede le dossier ; sinon il faut hacher. Aucune erreur
// n'est remontée : r vaut nil, et le journal dit pourquoi, sauf pour un job
// annulé. Un de ces torrents encore en cours arrête tout : busy dit alors quel
// client et où il en est, et rien n'est repris ni haché. progress reçoit le nom
// du client dont le .torrent est relu, puis les morceaux relus et leur total.
func reuseFromClients(ctx context.Context, env *crossseed.Env, src source.Source, p *maketorrent.Plan, createdBy string, progress func(client string, done, total int)) (r *reuse, busy string) {
	logf := reuseLogf(ctx, p.Name)
	seeders, busy := seedersOf(ctx, env, src, p, logf)
	if busy != "" {
		logf("torrent en cours : arrêt (%s)", busy)
		return nil, busy
	}
	if len(seeders) == 0 {
		logf("aucun torrent de tes clients ne seede ce dossier : hachage complet")
		return nil, ""
	}
	for _, s := range seeders {
		if r := cachedReuse(p, s.e.Hash); r != nil {
			logf("repris du cache, torrent de %s qui seede ce dossier %s", s.target.Name, s.e.Hash)
			return r, ""
		}
		if r := reuseSeeder(ctx, src, p, s, createdBy, progress, logf); r != nil {
			return r, ""
		}
	}
	return nil, ""
}

// reuseSeeder exporte le .torrent du torrent s et le reprend s'il correspond
// au dossier ; nil sinon, le journal dit pourquoi.
func reuseSeeder(ctx context.Context, src source.Source, p *maketorrent.Plan, s seeder, createdBy string, progress func(client string, done, total int), logf func(string, ...any)) *reuse {
	ectx, ecancel := context.WithTimeout(ctx, reuseClientTimeout)
	b, err := s.target.Client.Export(ectx, s.e.Hash)
	ecancel()
	if err != nil {
		logf("export du torrent qui seede ce dossier %s impossible : %v", s.e.Hash, err)
		return nil
	}
	t, err := torrent.Parse(b)
	if err != nil {
		logf(".torrent du torrent qui seede ce dossier %s illisible : %v", s.e.Hash, err)
		return nil
	}
	files, extra, why := reusable(p, t)
	if why != "" {
		logf("torrent qui seede ce dossier %s ne correspond pas : %s", s.e.Hash, why)
		return nil
	}
	q := reusedPlan(p, t, files)
	if !sameData(ctx, src, t, q.Files, func(done, total int) { progress(s.target.Name, done, total) }) {
		logf("torrent qui seede ce dossier %s : les données lues ne correspondent pas à ses empreintes", s.e.Hash)
		return nil
	}
	out, err := q.Encode(t.PieceLength, t.Pieces, createdBy)
	if err != nil {
		logf("encodage impossible : %v", err)
		return nil
	}
	logf("empreintes de torrent qui seede ce dossier %s reprises", s.e.Hash)
	if len(extra) > 0 {
		skipped := make([]string, len(extra))
		for i, f := range extra {
			skipped[i] = f.Rel
		}
		logf("fichiers du dossier laissés hors du .torrent : %s", strings.Join(skipped, ", "))
	}
	p.ReusePut(s.e.Hash, out)
	return newReuse(p, t, out, extra)
}

// ReuseSeeded dit, sans rien exporter ni relire, si un torrent de tes clients
// seede le dossier de la publication id, et, quand l'un d'eux est encore en
// cours, pourquoi il ne peut pas servir (busy). Faux sans reprise réglée.
func (m *Manager) ReuseSeeded(ctx context.Context, id string) (seeds bool, busy string) {
	m.mu.Lock()
	j := m.jobs[id]
	var (
		env  *crossseed.Env
		src  source.Source
		plan *maketorrent.Plan
	)
	if j != nil {
		env, src, plan = j.reuseEnv, j.src, j.plan
	}
	m.mu.Unlock()
	if env == nil {
		return false, ""
	}
	return reuseSeeded(ctx, env, src, plan)
}

// ReuseSeededAt : ReuseSeeded pour le dossier where, sans publication : il est
// listé, rien n'est haché. Faux sans reprise réglée ; erreur si la liste des
// fichiers est illisible.
func (m *Manager) ReuseSeededAt(parent context.Context, src source.Source, where string) (seeds bool, busy string, err error) {
	if err := private(src, where); err != nil {
		return false, "", err
	}
	env, err := m.clients()
	if err != nil {
		return false, "", err
	}
	if !env.Cfg.ReuseClientTorrent {
		return false, "", nil
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	plan, err := src.Scan(ctx, where, env.Cfg.ExcludeList())
	if err != nil {
		return false, "", err
	}
	seeds, busy = reuseSeeded(parent, env, src, plan)
	return seeds, busy, nil
}

func reuseSeeded(ctx context.Context, env *crossseed.Env, src source.Source, plan *maketorrent.Plan) (bool, string) {
	list, busy := seedersOf(ctx, env, src, plan, reuseLogf(ctx, plan.Name))
	return len(list) > 0, busy
}

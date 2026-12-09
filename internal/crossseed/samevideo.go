package crossseed

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/links"
	"github.com/V3x0rV3x/D3X/internal/torrent"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

// « Même vidéo sur V3X » à ajouter (YataReborn, 28/11/26 : God Save the Tuche,
// la fiche V3X ajoute un .nfo dans le dossier ; L'Homme Parfait, la fiche V3X
// est le .mkv seul, sa copie un dossier avec le .mkv et un .nfo). La vidéo est
// la même à l'octet près, seule la forme change : la release V3X est posée sur
// ta copie, et s'il lui manque des fichiers, ce ne sont que de petites annexes
// (.nfo, image, sous-titre : mêmes limites que « À compléter » de la
// Médiathèque) que le client télécharge après la vérification. Les fichiers de
// ta copie que la fiche n'a pas sont ignorés. Le torrent ne démarre que si
// tout le reste est vérifié ; une annexe ne prend jamais la place d'un fichier
// qui existe déjà.

// sameVideoCanAdd : texte d'une ligne « Même vidéo » qu'on peut ajouter.
const sameVideoCanAdd = " : D3X peut la poser sur ta copie (le client ne télécharge au plus que de petits fichiers annexes, .nfo ou sous-titres)"

// PairSubset associe les fichiers de la release V3X (v) à ceux de ta copie
// (local) de même taille, comme planRenames, mais sans exiger le même nombre :
// les fichiers V3X sans équivalent sont rendus dans missing, ceux de ta copie
// en trop sont ignorés.
func PairSubset(v, local []torrent.File) (pairs []client.Rename, missing []torrent.File) {
	bySize := map[int64][]int{}
	for i, f := range local {
		bySize[f.Size] = append(bySize[f.Size], i)
	}
	type cand struct {
		vi, li int
		score  float64
	}
	var cands []cand
	for vi, f := range v {
		for _, li := range bySize[f.Size] {
			cands = append(cands, cand{vi, li, pairScore(f.Path, local[li].Path)})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if v[cands[i].vi].Path != v[cands[j].vi].Path {
			return v[cands[i].vi].Path < v[cands[j].vi].Path
		}
		return local[cands[i].li].Path < local[cands[j].li].Path
	})
	to := make([]int, len(v))
	for i := range to {
		to[i] = -1
	}
	lUsed := make([]bool, len(local))
	for _, c := range cands {
		if to[c.vi] >= 0 || lUsed[c.li] {
			continue
		}
		to[c.vi], lUsed[c.li] = c.li, true
	}
	for vi, f := range v {
		if to[vi] < 0 {
			missing = append(missing, f)
			continue
		}
		pairs = append(pairs, client.Rename{Index: f.Index, From: f.Path, To: local[to[vi]].Path})
	}
	return pairs, missing
}

// guardPaired : le client réécrit, avec les données de la fiche, la part de chaque
// fichier apparié qui tombe dans un morceau à télécharger. Un fichier dont
// aucun morceau n'est vérifié (tous sont à télécharger) pourrait être réécrit
// sans qu'on sache s'il a le même contenu, l'original d'un lien physique
// compris : il passe des fichiers appariés aux fichiers manquants.
func guardPaired(t *torrent.Torrent, pairs []client.Rename, missing []torrent.File) ([]client.Rename, []torrent.File) {
	dl := downloadPieces(t, missing)
	if len(dl) == 0 {
		return pairs, missing
	}
	byIndex := map[int]torrent.File{}
	for _, f := range t.Files {
		byIndex[f.Index] = f
	}
	var kept []client.Rename
	for _, p := range pairs {
		f := byIndex[p.Index]
		verified := f.Size <= 0
		for i := f.Offset / t.PieceLength; !verified && f.Size > 0 && i <= (f.Offset+f.Size-1)/t.PieceLength; i++ {
			verified = !dl[i]
		}
		if verified {
			kept = append(kept, p)
		} else {
			missing = append(missing, f)
		}
	}
	return kept, missing
}

// biggestPaired : le plus gros fichier de la release V3X (la vidéo) est bien
// un de ceux de ta copie.
func biggestPaired(v []torrent.File, pairs []client.Rename) bool {
	big := -1
	for i, f := range v {
		if big < 0 || f.Size > v[big].Size {
			big = i
		}
	}
	if big < 0 {
		return false
	}
	for _, p := range pairs {
		if p.Index == v[big].Index {
			return true
		}
	}
	return false
}

// extraDir : les fichiers de ta copie sont ceux de la release V3X rangés dans
// un dossier de plus (« Film/Film.mkv » contre « Film.mkv ») : la release V3X
// se pose dans ce dossier, sans rien renommer. "" et true : mêmes chemins.
func extraDir(pairs []client.Rename) (string, bool) {
	dir, first := "", true
	for _, p := range pairs {
		d := ""
		if p.To != p.From {
			if !strings.HasSuffix(p.To, "/"+p.From) {
				return "", false
			}
			d = strings.TrimSuffix(p.To, "/"+p.From)
		}
		if !first && d != dir {
			return "", false
		}
		dir, first = d, false
	}
	return dir, !first
}

// mapMissing : où ranger les annexes manquantes pour qu'elles tombent à côté
// de ta copie. Quand tous les fichiers appariés changent de racine de la même
// façon (« Release.V3X/x » devient « Ta.Copie/x », ou « x » seul), les annexes
// suivent ; si les noms changent aussi, elles vont à la racine de ta copie
// (« Ta.Copie/… ») plutôt que dans un dossier à part ; sinon elles gardent le
// chemin de la release V3X.
func mapMissing(pairs []client.Rename, missing []torrent.File) []client.Rename {
	root, prefix, ok := "", "", len(pairs) > 0
	lroot, okRoot := "", len(pairs) > 0
	for i, p := range pairs {
		j := strings.IndexByte(p.From, '/')
		if j <= 0 {
			ok, okRoot = false, false
			break
		}
		lr := ""
		if k := strings.IndexByte(p.To, '/'); k > 0 {
			lr = p.To[:k]
		}
		rest := p.From[j+1:]
		pre, same := "", p.To == rest || strings.HasSuffix(p.To, "/"+rest)
		if same {
			pre = strings.TrimSuffix(p.To, rest)
		}
		if i == 0 {
			root, prefix, lroot, ok = p.From[:j], pre, lr, same
			continue
		}
		if p.From[:j] != root {
			ok, okRoot = false, false
			break
		}
		if !same || pre != prefix {
			ok = false
		}
		if lr != lroot {
			okRoot = false
		}
	}
	out := make([]client.Rename, 0, len(missing))
	for _, f := range missing {
		to := f.Path
		if rest, under := strings.CutPrefix(f.Path, root+"/"); under {
			switch {
			case ok:
				to = prefix + rest
			case okRoot && lroot != "":
				to = lroot + "/" + rest
			case okRoot:
				to = rest
			}
		}
		out = append(out, client.Rename{Index: f.Index, From: f.Path, To: to})
	}
	return out
}

// freeFor : les annexes à télécharger ne doivent rien écraser. Un chemin pris
// par un fichier de ta copie (une autre annexe sous le même nom) ou présent
// sur le disque est refusé, comme un disque qu'on ne peut pas vérifier.
func freeFor(targets []string, local []torrent.File, lookup lookupFunc) error {
	localSet := map[string]bool{}
	for _, f := range local {
		localSet[strings.ToLower(f.Path)] = true
	}
	for _, rel := range targets {
		if localSet[strings.ToLower(rel)] {
			return &finalError{"« " + rel + " » existe déjà dans ta copie, avec un autre contenu : le télécharger l'écraserait"}
		}
		exists, supported, err := lookup(rel)
		if err != nil {
			return errors.New("vérification du disque impossible : " + err.Error())
		}
		if !supported {
			return errors.New("D3X ne peut pas vérifier le disque de ton client (nécessaire avant de télécharger les petits fichiers manquants) : client sur la même machine, qBittorrent 5 ou Deluge, ou indique où D3X voit ce dossier")
		}
		if exists {
			return errors.New("« " + rel + " » existe déjà sur le disque : le télécharger l'écraserait")
		}
	}
	return nil
}

// finalError : un refus que rien ne changera tout seul (la vidéo de la fiche
// absente de ta copie, des fichiers qui ne sont pas des annexes, un nom pris
// par un fichier de ta copie) : la ligne ne se retente pas.
type finalError struct{ Reason string }

func (e *finalError) Error() string { return e.Reason }

// incompleteError : refus définitif parce qu'il manque à ta copie plus que de
// petites annexes. bytes : ce que « Compléter depuis V3X » téléchargerait, 0
// quand rien de la fiche n'est apparié à ta copie.
type incompleteError struct {
	*finalError
	bytes int64
}

func (e *incompleteError) Unwrap() error { return e.finalError }

// incomplete : le refus définitif reason. bytes : ce que « Compléter depuis
// V3X » téléchargerait, 0 quand rien de la fiche n'est apparié à ta copie ou
// qu'aucune stratégie de pose ne convient (la raison s'ajoute alors).
func (e *Engine) incomplete(ctx context.Context, tg Target, cfg *config.Config, t *torrent.Torrent, save, self string, local []torrent.File, pairs []client.Rename, missing []torrent.File, all []client.Torrent, reason string) error {
	ie := &incompleteError{finalError: &finalError{reason}}
	b, _, ok := toDownload(t, missing)
	if len(pairs) == 0 || !ok {
		return ie
	}
	if _, err := e.planPlace(ctx, tg, cfg, e.linkerFor(cfg, tg), t, save, self, local, pairs, missing, all); err != nil {
		ie.Reason += " ; « Compléter depuis V3X » est impossible : " + placeReason(err)
		return ie
	}
	ie.bytes = b
	return ie
}

// placeReason : le texte d'un refus de planPlace.
func placeReason(err error) string {
	var le *LinkError
	if errors.As(err, &le) {
		return le.Reason
	}
	return err.Error()
}

// isFinal dit si err est un refus définitif (un *finalError). Toute autre
// erreur est réglable : emplacement occupé, disque invérifiable, client qui ne
// renomme pas, liens impossibles, client injoignable.
func isFinal(err error) bool {
	var fe *finalError
	return errors.As(err, &fe)
}

// sameVideoCand : une copie sur laquelle la release V3X peut se poser, avec
// la stratégie que planPlace a retenue pour elle.
type sameVideoCand struct {
	row     Row
	tg      Target
	cfg     *config.Config
	save    string
	local   []torrent.File
	pairs   []client.Rename
	missing []torrent.File
	minP    float64
	dl      int64
	all     []client.Torrent
	plan    copyPlan
}

// prepareCopy : ce qu'il faut pour poser t sur la copie cr, ou le refus
// (un *finalError quand il est définitif). complete : poser la fiche même si
// des fichiers qui ne sont pas des annexes manquent, le client les télécharge.
func (e *Engine) prepareCopy(ctx context.Context, env *Env, tg Target, cr Row, t *torrent.Torrent, complete bool) (*sameVideoCand, error) {
	q, cfg := tg.Client, WithCategory(env.Cfg, cr.category)
	files, _, err := q.Files(ctx, cr.hash)
	if err != nil {
		return nil, errors.New("fichiers de ta copie illisibles : " + err.Error())
	}
	var local []torrent.File
	for _, f := range files {
		if !torrent.IsPadPath(f.Path) {
			local = append(local, f)
		}
	}
	if len(local) == 0 {
		return nil, errors.New("fichiers de ta copie illisibles")
	}
	root := local[0].Path
	if i := strings.IndexByte(root, '/'); i >= 0 {
		root = root[:i]
	}
	save, ok := saveDir(cr.contentPath, root)
	if !ok && len(local) == 1 {
		save, ok = saveDir(cr.contentPath, local[0].Path)
	}
	if !ok {
		return nil, errors.New("emplacement de ta copie introuvable dans le client")
	}
	pairs, missing := PairSubset(t.Files, local)
	pairs, missing = guardPaired(t, pairs, missing)
	var minP float64
	var dl int64
	var reason string
	switch {
	case complete:
		b, p, ok := toDownload(t, missing)
		if len(pairs) == 0 || !ok {
			return nil, &finalError{"aucun fichier de la release V3X n'a d'équivalent de même taille dans ta copie"}
		}
		if len(missing) > 0 {
			minP, dl = p, b
		}
	case !biggestPaired(t.Files, pairs):
		reason = "la vidéo de la release V3X n'a pas d'équivalent de même taille dans ta copie"
	case len(missing) > 0:
		_, p, ok := completable(t, missing)
		if !ok {
			reason = fmt.Sprintf("il manque à ta copie %d fichier%s de la release V3X, pas seulement de petites annexes (.nfo, image, sous-titre) : ajout impossible", len(missing), plural(len(missing)))
		}
		minP = p
	}
	all, err := q.List(ctx, nil)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return nil, e.incomplete(ctx, tg, cfg, t, save, cr.contentPath, local, pairs, missing, all, reason)
	}
	plan, err := e.planPlace(ctx, tg, cfg, e.linkerFor(cfg, tg), t, save, cr.contentPath, local, pairs, missing, all)
	if err != nil {
		var le *LinkError
		if errors.As(err, &le) {
			return nil, errors.New(le.Reason)
		}
		return nil, err
	}
	return &sameVideoCand{row: cr, tg: tg, cfg: cfg, save: save, local: local, pairs: pairs, missing: missing, minP: minP, dl: dl, all: all, plan: plan}, nil
}

// addSameVideo : la release V3X posée sur ta copie, dans le client tg qui l'a.
// Dans l'ordre : même rangement (aucun renommage, n'importe quel client),
// dossier de la fiche retiré (qBittorrent), renommages dans le client, liens
// physiques dans le dossier de liens. Quand plusieurs copies correspondent à
// la fiche, la pose la plus simple l'emporte, et une copie refusée pour une
// raison réglable laisse la place à la suivante. Le refus rendu est définitif
// (StSameVideoNo) quand toutes les copies le sont. Quand r.completeMax > 0, la
// fiche est posée même s'il manque à la copie plus que de petites annexes :
// c'est le choix du membre, jamais celui de D3X, et la copie qui télécharge le
// moins passe d'abord, aucune ne télécharge plus que completeMax. Un refus
// réglable laisse alors la ligne en StSameVideoNo avec son bouton. Un refus
// définitif pour ce motif, avec au moins un seeder sur la fiche, laisse dans
// r.Complete ce que compléter téléchargerait.
func (e *Engine) addSameVideo(ctx context.Context, env *Env, tg Target, r *Row) (string, string) {
	m := r.Match
	complete, kept := r.completeMax > 0, r.Complete
	r.Complete = 0
	retry := func(msg string) (string, string) {
		if complete {
			r.Complete = kept
			return StSameVideoNo, msg
		}
		return StSameVideo, msg
	}
	raw, err := env.V3X.DownloadTorrent(ctx, &v3x.Retry{}, m.ID)
	if err != nil {
		return retry(err.Error())
	}
	t, err := torrent.Parse(raw)
	if err != nil {
		return StSameVideoNo, "le .torrent reçu de V3X est illisible"
	}
	if !strings.EqualFold(t.InfoHash, m.InfoHash) {
		return StSameVideoNo, "le .torrent reçu ne correspond pas à la fiche (info-hash différent)"
	}
	copies := r.copies()
	var cands []*sameVideoCand
	var refusals []error
	for _, c := range copies {
		ctg := tg
		if c.Client != r.Client {
			p := env.Get(c.Client)
			if p == nil {
				refusals = append(refusals, env.Unreachable(c.Client))
				continue
			}
			ctg = *p
		}
		cand, err := e.prepareCopy(ctx, env, ctg, r.withCopy(c), t, complete)
		if err != nil {
			refusals = append(refusals, err)
			continue
		}
		cands = append(cands, cand)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].dl != cands[j].dl {
			return cands[i].dl < cands[j].dl
		}
		return cands[i].plan.kind < cands[j].plan.kind
	})
	for _, c := range cands {
		if complete && c.dl > r.completeMax {
			refusals = append(refusals, errors.New("cette copie téléchargerait "+humanSize(c.dl)+", plus que les "+humanSize(r.completeMax)+" annoncés"))
			continue
		}
		hash, detail, err := e.PlaceOnCopy(ctx, c.tg, c.cfg, e.linkerFor(c.cfg, c.tg), r.Key, m.ID, raw, t, c.save, c.row.contentPath, c.local, c.pairs, c.missing, c.all)
		if err != nil {
			var le *LinkError
			switch {
			case errors.Is(err, ErrInClient):
				return StInClient, ""
			case errors.As(err, &le):
				refusals = append(refusals, errors.New(le.Reason))
				continue
			case hash == "":
				refusals = append(refusals, err)
				continue
			}
			return StFailed, err.Error()
		}
		if c.minP > 0 {
			e.allowMissing(hash, c.minP, c.dl)
			detail += downloadText(c.dl, len(c.missing))
		}
		if len(copies) > 1 && c.row.Path != "" {
			detail += " (copie « " + c.row.Path + " »)"
		}
		return StChecking, detail
	}
	for _, err := range refusals {
		if !isFinal(err) {
			return retry(err.Error())
		}
	}
	var best *incompleteError
	for _, err := range refusals {
		var ie *incompleteError
		if errors.As(err, &ie) && ie.bytes > 0 && (best == nil || ie.bytes < best.bytes) {
			best = ie
		}
	}
	if best == nil {
		return StSameVideoNo, refusals[0].Error()
	}
	if m.Seeders <= 0 {
		return StSameVideoNo, best.Error() + " ; aucun seeder sur V3X pour télécharger ce qui manque"
	}
	r.Complete = best.bytes
	return StSameVideoNo, best.Error()
}

// downloadText : ce que le client télécharge après la vérification, pour n
// fichiers manquants dont dl octets sont à télécharger (0 : de petites annexes).
func downloadText(dl int64, n int) string {
	switch {
	case dl > 0:
		return " ; après la vérification, le client télécharge " + humanSize(dl) + " depuis V3X (ce qui manque à ta copie), puis seede"
	case n == 1:
		return " ; après la vérification, le client télécharge le petit fichier manquant, puis seede"
	}
	return fmt.Sprintf(" ; après la vérification, le client télécharge les %d petits fichiers manquants, puis seede", n)
}

// placeKind : la stratégie retenue par planPlace.
type placeKind int

const (
	placeSame   placeKind = iota + 1 // même rangement : ajout tel quel
	placeStrip                       // ajout sans le dossier racine du .torrent
	placeRename                      // renommages dans le client
	placeLinked                      // liens physiques
)

// copyPlan : la stratégie de PlaceOnCopy et ce qu'elle exige : dest et d pour
// placeSame, wr pour placeStrip, ren pour les deux suivantes.
type copyPlan struct {
	kind placeKind
	dest string
	d    string
	wr   string
	ren  []client.Rename
}

// planPlace choisit, sans rien ajouter au client, la stratégie de PlaceOnCopy,
// dans l'ordre de « Même vidéo », et refuse (avec la raison) quand aucune ne
// convient.
func (e *Engine) planPlace(ctx context.Context, tg Target, cfg *config.Config, link Linker, t *torrent.Torrent, save, self string, local []torrent.File, pairs []client.Rename, missing []torrent.File, all []client.Torrent) (copyPlan, error) {
	q := tg.Client
	missRen := mapMissing(pairs, missing)

	// 1. Même rangement : la release V3X tombe telle quelle sur ta copie, au
	//    besoin dans son dossier (fiche au fichier seul, copie en dossier).
	if d, ok := extraDir(pairs); ok {
		dest := save
		if d != "" {
			dest = clientJoin(save, d)
		}
		targets := make([]string, len(missing))
		for i, f := range missing {
			targets[i] = f.Path
		}
		inLocal := local
		if d != "" {
			// Chemins de ta copie vus depuis ce dossier.
			inLocal = nil
			for _, f := range local {
				if strings.HasPrefix(f.Path, d+"/") {
					inLocal = append(inLocal, torrent.File{Path: strings.TrimPrefix(f.Path, d+"/"), Size: f.Size})
				}
			}
		}
		if len(targets) > 0 {
			if err := freeFor(targets, inLocal, diskLookup(ctx, q, dest, tg.PathMap)); err != nil {
				return copyPlan{}, err
			}
		}
		return copyPlan{kind: placeSame, dest: dest, d: d}, nil
	}

	ren := append(append([]client.Rename{}, pairs...), missRen...)
	missTo := make([]string, len(missRen))
	for i, p := range missRen {
		missTo[i] = p.To
	}
	// 2. La fiche range seulement ta copie dans un dossier en plus : ajoutée
	//    sans ce dossier, aucun renommage.
	if wr := wrappedRoot(ren); wr != "" && canStripRoot(q) {
		if len(missTo) > 0 {
			if err := freeFor(missTo, local, diskLookup(ctx, q, save, tg.PathMap)); err != nil {
				return copyPlan{}, err
			}
		}
		return copyPlan{kind: placeStrip, wr: wr, ren: ren}, nil
	}
	// 3. Renommages dans le client.
	var renErr error
	if q.CanRename() {
		lookup := diskLookup(ctx, q, save, tg.PathMap)
		renErr = renameSafe(ren, local, save, self, all, lookup)
		if renErr == nil && len(missTo) > 0 {
			renErr = freeFor(missTo, local, lookup)
		}
		if renErr == nil {
			return copyPlan{kind: placeRename, ren: ren}, nil
		}
	}
	// 4. Liens physiques dans le dossier de liens : ta copie n'est pas touchée,
	//    les annexes sont téléchargées à côté des liens.
	if link != nil {
		if len(missing) > 0 && cfg.Links.Symbolic {
			return copyPlan{}, &LinkError{Reason: "compléter n'est pas possible avec des liens symboliques : le client doit pouvoir écrire les morceaux qui touchent tes fichiers"}
		}
		if _, _, err := linkedPairs(tg, t, save, pairs, all); err != nil {
			return copyPlan{}, err
		}
		return copyPlan{kind: placeLinked}, nil
	}
	if renErr != nil {
		if isFinal(renErr) {
			return copyPlan{}, &finalError{renErr.Error() + " : ajout à faire à la main"}
		}
		return copyPlan{}, errors.New(renErr.Error() + " : ajout à faire à la main")
	}
	return copyPlan{}, errors.New(q.Kind() + " ne sait pas renommer les fichiers d'un torrent : ajout impossible (ou active les liens dans les réglages)")
}

// CanPlaceOnCopy dit si PlaceOnCopy trouverait une stratégie, sans rien ajouter
// au client : l'erreur est la raison du refus.
func (e *Engine) CanPlaceOnCopy(ctx context.Context, tg Target, cfg *config.Config, link Linker, t *torrent.Torrent, save, self string, local []torrent.File, pairs []client.Rename, missing []torrent.File, all []client.Torrent) error {
	_, err := e.planPlace(ctx, tg, cfg, link, t, save, self, local, pairs, missing, all)
	return err
}

// CanPlaceLinked dit si PlaceLinked trouverait la place de ses liens.
func (e *Engine) CanPlaceLinked(tg Target, t *torrent.Torrent, save string, pairs []client.Rename, all []client.Torrent) error {
	_, _, err := linkedPairs(tg, t, save, pairs, all)
	return err
}

// ProbeLinks crée puis retire un lien d'essai vers le premier fichier apparié,
// dans le dossier de liens de tg : l'erreur (un *LinkError) dit pourquoi
// PlaceLinked échouerait (autre disque, droit d'écriture). Le lien d'essai est
// retiré aussitôt, le fichier d'origine n'est pas touché.
func (e *Engine) ProbeLinks(ctx context.Context, tg Target, link Linker, t *torrent.Torrent, save string, pairs []client.Rename) error {
	dir, lp, err := linkedPairs(tg, t, save, pairs, nil)
	if err != nil || len(lp) == 0 {
		return err
	}
	probe := []links.Pair{{Src: lp[0].Src, Dst: clientJoin(dir, ".d3x-essai"), Size: lp[0].Size}}
	if err := link(ctx, tg.PathMap, dir, probe, false); err != nil {
		return &LinkError{Reason: "liens : " + err.Error(), Err: err}
	}
	_ = link(context.Background(), tg.PathMap, dir, probe, true)
	return nil
}

// PlaceOnCopy pose le .torrent t sur une copie locale aux noms éventuellement
// différents : save est le dossier (vu par le client) qui la contient, local
// ses fichiers (chemins relatifs à save), self son emplacement dans le client
// s'il y est, sinon "". link crée les liens du dernier recours (nil : aucun).
// Mêmes stratégies, dans l'ordre, que « Même vidéo » (voir planPlace). Rend le
// hash ajouté et le détail ; un refus avant tout ajout rend hash == "" et une
// erreur (un *LinkError pour une raison de liens).
func (e *Engine) PlaceOnCopy(ctx context.Context, tg Target, cfg *config.Config, link Linker, key, id string, raw []byte, t *torrent.Torrent, save, self string, local []torrent.File, pairs []client.Rename, missing []torrent.File, all []client.Torrent) (hash, detail string, err error) {
	pl, err := e.planPlace(ctx, tg, cfg, link, t, save, self, local, pairs, missing, all)
	if err != nil {
		return "", "", err
	}
	switch pl.kind {
	case placeSame:
		hash, err = e.AddAndVerify(ctx, tg, cfg, key, id, raw, pl.dest)
		where := "sur ta copie, rien ne bouge sur le disque"
		if pl.d != "" {
			where = "dans le dossier « " + pl.d + " » de ta copie, rien ne bouge sur le disque"
		}
		return hash, "posée " + where, err
	case placeStrip:
		hash, _, err = e.addAndRename(ctx, tg, cfg, key, id, raw, save, pl.ren, true)
		return hash, "ajoutée sans le dossier « " + pl.wr + " » du .torrent, rien ne bouge sur le disque", err
	case placeRename:
		var n int
		hash, n, err = e.addAndRename(ctx, tg, cfg, key, id, raw, save, pl.ren, false)
		return hash, fmt.Sprintf("%d nom%s ajusté%s dans le client, rien ne bouge sur le disque", n, plural(n), plural(n)), err
	}
	return e.sameVideoLinked(ctx, tg, cfg, key, id, link, raw, t, save, pairs, all)
}

// PlaceLinked : la dernière stratégie de PlaceOnCopy seule, par liens dans le
// dossier de liens de tg (link ne doit pas être nil), pour qui préfère les liens
// aux renommages dans le client.
func (e *Engine) PlaceLinked(ctx context.Context, tg Target, cfg *config.Config, link Linker, key, id string, raw []byte, t *torrent.Torrent, save string, pairs []client.Rename, all []client.Torrent) (hash, detail string, err error) {
	return e.sameVideoLinked(ctx, tg, cfg, key, id, link, raw, t, save, pairs, all)
}

// linkedPairs : les liens à poser pour les fichiers appariés, dans le dossier de
// liens de tg, et le refus (un *LinkError) quand un torrent y a déjà la place.
func linkedPairs(tg Target, t *torrent.Torrent, save string, pairs []client.Rename, all []client.Torrent) (string, []links.Pair, error) {
	dir := strings.TrimSpace(tg.LinksDir)
	size := map[int]int64{}
	for _, f := range t.Files {
		size[f.Index] = f.Size
	}
	roots := map[string]bool{}
	lp := make([]links.Pair, 0, len(pairs))
	for _, p := range pairs {
		root := p.From
		if i := strings.IndexByte(root, '/'); i >= 0 {
			root = root[:i]
		}
		roots[root] = true
		lp = append(lp, links.Pair{Src: clientJoin(save, p.To), Dst: clientJoin(dir, p.From), Size: size[p.Index]})
	}
	for root := range roots {
		if occupied(all, clientJoin(dir, root)) {
			return "", nil, &LinkError{Reason: "« " + root + " » est déjà l'emplacement d'un torrent dans ton dossier de liens"}
		}
	}
	return dir, lp, nil
}

// sameVideoLinked : comme addLinked, pour les seuls fichiers appariés ; les
// annexes manquantes seront téléchargées dans le dossier de liens.
func (e *Engine) sameVideoLinked(ctx context.Context, tg Target, cfg *config.Config, key, id string, link Linker, raw []byte, t *torrent.Torrent, save string, pairs []client.Rename, all []client.Torrent) (string, string, error) {
	dir, lp, err := linkedPairs(tg, t, save, pairs, all)
	if err != nil {
		return "", "", err
	}
	hash, err := e.linkAndAdd(ctx, tg, cfg, link, dir, lp, key, id, raw)
	return hash, fmt.Sprintf("%d lien%s physique%s dans « %s », ta copie n'est pas touchée", len(lp), plural(len(lp)), plural(len(lp)), dir), err
}

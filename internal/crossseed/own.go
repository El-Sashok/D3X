package crossseed

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/V3x0rV3x/D3X/internal/journal"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

// Publications de D3X : la release qu'on vient de publier reste dans « Pas sur
// V3X » mais n'est plus publiable. Elle passe dans « Déjà en seed pour V3X »
// dès que sa fiche est en ligne et vérifiée, sans attendre une analyse.

var (
	// ownEvery : au plus un appel à V3X, pour toutes les fiches en attente.
	ownEvery = 10 * time.Minute
	// ownMaxAge : une fiche que V3X ne valide ni ne retire en un mois n'est plus suivie.
	ownMaxAge = 30 * 24 * time.Hour
)

// ownPub est une publication de D3X dont la fiche n'est pas encore passée dans
// « Déjà en seed pour V3X ».
type ownPub struct {
	ID       string
	InfoHash string
	Name     string
	Client   string
	// Active : l'envoi a été accepté en ligne tout de suite.
	Active bool
	// GoneBefore : une fiche retirée du même contenu existait déjà à l'envoi,
	// V3X ne dit pas laquelle : son « retirée » ne prouve rien sur celle-ci.
	GoneBefore bool
	Since      time.Time
	Sig        Sig
	// path : l'emplacement du torrent publié vu par son client, connu une fois
	// lu dans la liste du client.
	path string
}

// Own : la publication de D3X que porte une ligne « Pas sur V3X ».
type Own struct {
	ID  string `json:"id"`
	URL string `json:"url"`
	// State : checking (le client vérifie), failed, pending (en attente de
	// validation par le staff), published (envoi accepté en ligne).
	State    string  `json:"state"`
	Progress float64 `json:"progress,omitempty"`
	Detail   string  `json:"detail,omitempty"`
}

// TrackPublished suit une publication qui vient d'être envoyée (événement
// « published » du journal).
func (e *Engine) TrackPublished(ev journal.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ev.Detail != journal.DetailActive && !e.pendingOwnLocked() {
		e.ownAt = time.Now()
	}
	e.trackOwnLocked(ev)
	e.touch()
}

func (e *Engine) pendingOwnLocked() bool {
	for _, p := range e.own {
		if !p.Active {
			return true
		}
	}
	return false
}

func (e *Engine) trackOwnLocked(ev journal.Event) {
	h := strings.ToLower(ev.InfoHash)
	if h == "" || ev.ID == "" || (ev.Content == "" && ev.Sizes == "") {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	e.own[h] = &ownPub{ID: ev.ID, InfoHash: h, Name: ev.Name, Client: ev.Client, Active: ev.Detail == journal.DetailActive, GoneBefore: ev.Gone, Since: ev.At, Sig: Sig{Name: ev.Name, ContentHash: ev.Content, SizeHash: ev.Sizes, Total: ev.Total}}
}

// loadOwn reprend, de l'historique, les publications ni validées ni retirées.
func (e *Engine) loadOwn() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range journal.ByKind("published", "published_online", "published_gone") {
		if ev.Kind == "published" {
			if time.Since(ev.At) < ownMaxAge {
				e.trackOwnLocked(ev)
			}
			continue
		}
		delete(e.own, strings.ToLower(ev.InfoHash))
	}
}

// OwnPublication dit si D3X a déjà publié cette release (mêmes fichiers) et
// n'en a pas fini le suivi : Publier et le Lot la refusent. Rend la fiche.
func (e *Engine) OwnPublication(s Sig) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if p := e.ownMatchLocked(&s); p != nil {
		return p.ID, true
	}
	return "", false
}

// ownMatchLocked : la publication suivie qui a ces fichiers.
func (e *Engine) ownMatchLocked(s *Sig) *ownPub {
	for _, p := range e.own {
		if SameFiles(s, &p.Sig) {
			return p
		}
	}
	return nil
}

// SizeMatchMin : en dessous, deux releases de mêmes tailles peuvent l'être par
// hasard ; au-dessus, des tailles identiques à l'octet près désignent la même
// release (même seuil que les doublons de taille de V3X).
const SizeMatchMin = 100 << 20

// SameFiles : mêmes fichiers aux mêmes noms, ou à défaut les mêmes tailles, au-delà
// de SizeMatchMin ou sous le même nom de release.
func SameFiles(a, b *Sig) bool {
	if a.ContentHash != "" && a.ContentHash == b.ContentHash {
		return true
	}
	return a.SizeHash != "" && a.SizeHash == b.SizeHash && a.Total == b.Total && (a.Total >= SizeMatchMin || sameReleaseName(a.Name, b.Name))
}

// noteOwnPaths retient où chaque client voit le torrent publié.
func (e *Engine) noteOwnPaths(lists []Listed) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.own) == 0 {
		return
	}
	for _, l := range lists {
		for _, t := range l.List {
			if t.ContentPath == "" {
				continue
			}
			if p := e.own[strings.ToLower(t.Hash)]; p != nil {
				p.path, p.Client = normPath(t.ContentPath), l.Target.ID
			}
		}
	}
}

// ownHashes : les torrents publiés dont le suivi n'est pas fini. Leur
// tracker V3X ne vaut pas « déjà en seed » à l'analyse : la fiche peut encore
// être en attente.
func (e *Engine) ownHashes() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]bool, len(e.own))
	for h := range e.own {
		out[h] = true
	}
	return out
}

// ownShown : les lignes de « Pas sur V3X », ou celles d'où une publication a pu
// être faite (retirée de V3X, même vidéo sous une autre forme).
var ownShown = map[string]bool{StNone: true, StGone: true, StSameVideo: true, StSameVideoNo: true}

// ownOfLocked : la publication de cette ligne « Pas sur V3X ». Le contenu est
// le même quand la copie est au même endroit que le torrent publié, dans le
// même client ; sinon quand les fichiers sont les mêmes (copie en liens, autre
// client).
func (e *Engine) ownOfLocked(r *Row) *ownPub {
	if len(e.own) == 0 || !ownShown[r.Status] {
		return nil
	}
	copies := append([]RowCopy{{Client: r.Client, Path: r.contentPath}}, r.Alts...)
	for _, p := range e.own {
		for _, c := range copies {
			if p.path != "" && c.Client == p.Client && normPath(c.Path) == p.path {
				return p
			}
		}
	}
	if r.sig == nil {
		return nil
	}
	return e.ownMatchLocked(r.sig)
}

func (e *Engine) ownViewLocked(p *ownPub) *Own {
	o := &Own{ID: p.ID, URL: v3x.TorrentURL(p.ID), State: "pending"}
	if p.Active {
		o.State = "published"
	}
	if w := e.watches[p.InfoHash]; w != nil {
		o.State, o.Progress, o.Detail = "checking", w.Progress, w.Detail
		if w.Status == StFailed {
			o.State = "failed"
		}
	}
	return o
}

// seedingLocked : le torrent publié seede, d'après le suivi de son ajout. Un
// ajout en cours, échoué ou inconnu ne seede pas.
func (e *Engine) seedingLocked(h string) bool {
	if e.watches[h] != nil {
		return false
	}
	return e.final[h].Status == StSeeding
}

// closeOwnLocked met fin au suivi. En ligne : les lignes de cette publication
// passent dans « Déjà en seed pour V3X ». Sinon elles reviennent à leur état,
// avec la raison.
func (e *Engine) closeOwnLocked(p *ownPub, online bool, reason string) {
	for _, r := range e.rows {
		if e.ownOfLocked(r) != p {
			continue
		}
		if online {
			r.Status, r.Idle, r.Detail = StOnV3X, !e.seedingLocked(p.InfoHash), ""
			if r.Idle {
				r.Detail = idleText
			}
			r.Match = &v3x.Match{Kind: "self", ID: p.ID, Name: p.Name, InfoHash: p.InfoHash, Size: p.Sig.Total}
		} else {
			r.Detail = reason
		}
	}
	delete(e.own, p.InfoHash)
	kind := "published_gone"
	if online {
		kind = "published_online"
	}
	journal.Add(journal.Event{Kind: kind, Name: p.Name, InfoHash: p.InfoHash, ID: p.ID, Detail: reason})
	e.touch()
}

// reconcileOwnLocked : une analyse qui trouve la fiche en ligne pour une ligne
// (même info-hash) clôt la publication.
func (e *Engine) reconcileOwnLocked() {
	for _, p := range e.own {
		for _, r := range e.rows {
			if r.Status != StNone && r.Match != nil && strings.EqualFold(r.Match.InfoHash, p.InfoHash) {
				e.closeOwnLocked(p, true, "")
				break
			}
		}
	}
}

func (e *Engine) ownDue(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range e.own {
		if now.Sub(p.Since) > ownMaxAge {
			return true
		}
	}
	return e.pendingOwnLocked() && now.Sub(e.ownAt) >= ownEvery
}

// pollOwn demande à V3X, en un seul appel groupé et au plus toutes les
// ownEvery, ce que sont devenues les fiches envoyées en attente de validation.
// Seule une fiche en ligne répond par une correspondance : /api/d3x/match est
// le seul appel qui accepte plusieurs contenus à la fois, et aucun autre
// ne liste les envois en attente du membre.
func (e *Engine) pollOwn(now time.Time) {
	e.mu.Lock()
	var pend []*ownPub
	for _, p := range e.own {
		if now.Sub(p.Since) > ownMaxAge {
			reason := "fiche ni validée ni retirée en 30 jours : D3X ne la suit plus"
			if p.Active {
				reason = "fiche toujours pas en seed au bout de 30 jours : D3X ne la suit plus"
			}
			e.closeOwnLocked(p, false, reason)
		} else if !p.Active {
			pend = append(pend, p)
		}
	}
	if len(pend) == 0 || now.Sub(e.ownAt) < ownEvery {
		e.mu.Unlock()
		return
	}
	e.ownAt = now
	sort.Slice(pend, func(i, j int) bool { return pend[i].ID < pend[j].ID })
	if len(pend) > v3x.MatchBatchSize {
		pend = pend[:v3x.MatchBatchSize]
	}
	items := make([]v3x.MatchItem, len(pend))
	for i, p := range pend {
		items[i] = v3x.MatchItem{Key: p.ID, InfoHash: p.InfoHash, ContentHash: p.Sig.ContentHash, SizeHash: p.Sig.SizeHash, Total: p.Sig.Total}
	}
	e.mu.Unlock()

	env, err := e.clients()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := env.V3X.MatchBatch(ctx, nil, items)
	if err != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range pend {
		m := res[p.ID]
		if m == nil || e.own[p.InfoHash] != p {
			continue
		}
		switch {
		case m.Kind == "gone":
			if !p.GoneBefore && m.Gone != nil {
				e.closeOwnLocked(p, false, m.Gone.Text())
			}
		case m.ID == p.ID || strings.EqualFold(m.InfoHash, p.InfoHash):
			e.closeOwnLocked(p, true, "")
		}
	}
}

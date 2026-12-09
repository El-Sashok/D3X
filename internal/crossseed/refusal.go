package crossseed

import (
	"strings"

	"github.com/V3x0rV3x/D3X/internal/journal"
)

// Refus de pose : celui d'une ligne « Même vidéo » (définitif : « Pose
// impossible », ou réglable : « Réessayer ») reste attaché à sa clé de ligne et
// à la fiche refusée, dans l'historique, et se réapplique à chaque analyse et
// au redémarrage tant que la fiche et les fichiers de la copie sont les mêmes.

type refusal struct {
	ID, Content, Detail string
	Final               bool
	Complete            int64
}

// rememberRefusalLocked garde le refus que la ligne r vient d'essuyer, ou
// l'oublie si son ajout est passé.
func (e *Engine) rememberRefusalLocked(r *Row) {
	final := r.Status == StSameVideoNo
	if (!final && !r.Refused) || r.Match == nil || r.sig == nil {
		if e.refused[r.Key] != nil {
			delete(e.refused, r.Key)
			journal.Add(journal.Event{Kind: "refused_clear", Name: r.Name, InfoHash: r.hash, Client: r.Client})
		}
		return
	}
	e.refused[r.Key] = &refusal{ID: r.Match.ID, Content: r.sig.ContentHash, Detail: r.Detail, Final: final, Complete: r.Complete}
	kind := "refused"
	if final {
		kind = "refused_final"
	}
	journal.Add(journal.Event{Kind: kind, Name: r.Name, InfoHash: r.hash, Client: r.Client, ID: r.Match.ID, Content: r.sig.ContentHash, Detail: r.Detail, Bytes: r.Complete})
}

// loadRefused reprend, de l'historique, les refus de pose encore valables.
func (e *Engine) loadRefused() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range journal.ByKind("refused", "refused_final", "refused_clear") {
		key := strings.ToLower(ev.InfoHash) + "@" + ev.Client
		if ev.Kind == "refused_clear" {
			delete(e.refused, key)
			continue
		}
		e.refused[key] = &refusal{ID: ev.ID, Content: ev.Content, Detail: ev.Detail, Final: ev.Kind == "refused_final", Complete: ev.Bytes}
	}
}

// applyRefusalsLocked remet sur les lignes de l'analyse les refus gardés. Une
// ligne dont la fiche ou les fichiers ont changé, ou qui n'est plus « Même
// vidéo », les oublie.
func (e *Engine) applyRefusalsLocked(rows map[string]*Row) {
	for key, ref := range e.refused {
		r := rows[key]
		if r == nil {
			continue
		}
		if r.Status != StSameVideo || r.Match == nil || r.Match.ID != ref.ID || r.sig == nil || r.sig.ContentHash != ref.Content {
			delete(e.refused, key)
			journal.Add(journal.Event{Kind: "refused_clear", Name: r.Name, InfoHash: r.hash, Client: r.Client})
			continue
		}
		r.Detail = ref.Detail
		if ref.Final {
			r.Status, r.CanAdd, r.Complete = StSameVideoNo, false, ref.Complete
		} else {
			r.Refused = true
		}
	}
}

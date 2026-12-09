// Package journal tient l'historique de ce que D3X a fait (history.jsonl,
// une ligne JSON par événement, à côté de la configuration). Aucun secret.
package journal

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/V3x0rV3x/D3X/internal/config"
)

// Event est une ligne du journal.
type Event struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"` // crossseed, crossseed_failed, removed
	Name     string    `json:"name"`
	InfoHash string    `json:"infoHash,omitempty"`
	ID       string    `json:"id,omitempty"` // fiche V3X
	Detail   string    `json:"detail,omitempty"`
	Path     string    `json:"path,omitempty"` // release locale (publication, lot)
	// Publication : le client qui seede la release, son empreinte (fichiers et
	// tailles) et si une fiche retirée du même contenu existait déjà.
	Client  string `json:"client,omitempty"`
	Content string `json:"content,omitempty"`
	Sizes   string `json:"sizes,omitempty"`
	Total   int64  `json:"total,omitempty"`
	Gone    bool   `json:"gone,omitempty"`
	// Bytes : pour un refus de pose, ce que « Compléter depuis V3X » téléchargerait.
	Bytes int64 `json:"bytes,omitempty"`
}

// Détail d'un événement « published » : l'état de la fiche à l'envoi.
const (
	DetailActive  = "publiée"
	DetailPending = "en attente de validation"
)

var mu sync.Mutex

const file = "history.jsonl"

// Add ajoute un événement.
func Add(e Event) {
	mu.Lock()
	defer mu.Unlock()
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	p, err := config.Path(file)
	if err != nil {
		return
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(e)
	f.Write(append(b, '\n'))
}

// Last renvoie les n derniers événements, du plus récent au plus ancien.
func Last(n int) []Event {
	mu.Lock()
	defer mu.Unlock()
	p, err := config.Path(file)
	if err != nil {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	var all []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			all = append(all, e)
		}
	}
	out := make([]Event, 0, n)
	for i := len(all) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, all[i])
	}
	return out
}

// LastByPath renvoie, pour chaque release locale, son dernier événement
// (publication, décision du lot) : le lot ne repropose pas ce qui est fait.
func LastByPath() map[string]Event {
	mu.Lock()
	defer mu.Unlock()
	out := map[string]Event{}
	p, err := config.Path(file)
	if err != nil {
		return out
	}
	f, err := os.Open(p)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Path != "" {
			out[e.Path] = e
		}
	}
	return out
}

// ByKind renvoie, du plus ancien au plus récent, les événements de ces genres.
func ByKind(kinds ...string) []Event {
	mu.Lock()
	defer mu.Unlock()
	p, err := config.Path(file)
	if err != nil {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && slices.Contains(kinds, e.Kind) {
			out = append(out, e)
		}
	}
	return out
}

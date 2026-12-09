package batch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/V3x0rV3x/D3X/internal/journal"
	"github.com/V3x0rV3x/D3X/internal/mediainfo"
	"github.com/V3x0rV3x/D3X/internal/musicbrainz"
	"github.com/V3x0rV3x/D3X/internal/publish"
	"github.com/V3x0rV3x/D3X/internal/releases"
	"github.com/V3x0rV3x/D3X/internal/source"
	"github.com/V3x0rV3x/D3X/internal/v3x"
)

// fakeDeps : chaque méthode a un champ-fonction ; non défini, elle rend une
// valeur neutre. events garde le journal.
type fakeDeps struct {
	mu         sync.Mutex
	events     []journal.Event
	entries    []releases.Entry
	last       map[string]journal.Event
	holds      []time.Duration
	linksSet   map[string]bool
	linksErr   error
	tags       map[string][]string
	tagsErr    error
	skipTags   map[string]bool
	seeded     map[string]string
	seededErr  error
	seededAsk  []string        // les chemins demandés à Seeded
	tagsAsk    []string        // les chemins demandés à Tags
	clientOnly map[string]bool // PubStart : la release ne doit pas être hachée

	pubStart   func(path string) (*publish.Job, error)
	pubDup     func(path string) (*v3x.Match, error)
	pubGet     func(id string) (*publish.Job, bool)
	pubPublish func(id string, fields map[string]string) error
	context    func() (*Context, error)
	fiche      func(jobID string, in FicheInput) (*Fiche, error)
	tmdb       func(q string) ([]Work, error)
	tmdbCtx    func(ctx context.Context, q string) ([]Work, error) // à la place de tmdb, avec le contexte du lot
	redo       func(name string) (string, error)
	requests   func(name string) (json.RawMessage, error)
	mb         func(jobID string) (*musicbrainz.Result, error)
	prepared   func(key string) (*Prepared, bool)
	series     func(title string) *Work
	mediainfo  func(ctx context.Context, req mediainfo.Request) (string, error)
	pubRead    func(id string, index int) ([]byte, int64, error)
	policy     func(q PolicyQuery) (*PolicyStop, error)
	cancelled  []string
	dropped    []string
	noRetry    []string // appels au site reçus sans le Retry du lot
}

// sawCtx : chaque appel qui touche V3X doit recevoir le contexte du lot, avec
// son Retry (un 429 attend et réessaie au lieu de mettre la release en erreur).
func (d *fakeDeps) sawCtx(ctx context.Context, call string) {
	if v3x.Timeout(ctx, 0) > 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.noRetry = append(d.noRetry, call)
}

func (d *fakeDeps) PubSetLinks(id string, on bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.linksSet == nil {
		d.linksSet = map[string]bool{}
	}
	d.linksSet[id] = on
	return d.linksErr
}
func (d *fakeDeps) Tags(_ context.Context, _ source.Source, paths []string) (map[string][]string, error) {
	d.mu.Lock()
	d.tagsAsk = append([]string(nil), paths...)
	d.mu.Unlock()
	return d.tags, d.tagsErr
}
func (d *fakeDeps) SkipTags() map[string]bool { return d.skipTags }
func (d *fakeDeps) Seeded(_ context.Context, _ source.Source, paths []string) (map[string]string, error) {
	d.mu.Lock()
	d.seededAsk = append([]string(nil), paths...)
	d.mu.Unlock()
	return d.seeded, d.seededErr
}

func (d *fakeDeps) Source(id string) (source.Source, error) { return source.Local{}, nil }
func (d *fakeDeps) Exclude() []string                       { return nil }
func (d *fakeDeps) Entries(_ context.Context, _ source.Source, paths []string) ([]releases.Entry, error) {
	var out []releases.Entry
	for _, p := range paths {
		for _, e := range d.entries {
			if e.Path == p {
				out = append(out, e)
			}
		}
	}
	return out, nil
}
func (d *fakeDeps) LastByPath() map[string]journal.Event { return d.last }
func (d *fakeDeps) PubStart(ctx context.Context, _ source.Source, path string, clientOnly bool) (*publish.Job, error) {
	d.mu.Lock()
	if d.clientOnly == nil {
		d.clientOnly = map[string]bool{}
	}
	d.clientOnly[path] = clientOnly
	d.mu.Unlock()
	d.sawCtx(ctx, "PubStart")
	if d.pubStart == nil {
		return nil, errors.New("pas de publication dans ce test")
	}
	return d.pubStart(path)
}
func (d *fakeDeps) PubDuplicate(ctx context.Context, _ source.Source, path string) (*v3x.Match, error) {
	d.sawCtx(ctx, "PubDuplicate")
	if d.pubDup == nil {
		return nil, nil
	}
	return d.pubDup(path)
}
func (d *fakeDeps) PubGet(id string) (*publish.Job, bool) {
	if d.pubGet == nil {
		return nil, false
	}
	return d.pubGet(id)
}
func (d *fakeDeps) PubCancel(id string) {
	d.mu.Lock()
	d.cancelled = append(d.cancelled, id)
	d.mu.Unlock()
}
func (d *fakeDeps) cancelledCopy() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.cancelled...)
}
func (d *fakeDeps) PubPublish(ctx context.Context, id string, fields map[string]string) error {
	d.sawCtx(ctx, "PubPublish")
	if d.pubPublish == nil {
		return errors.New("pas de publication dans ce test")
	}
	return d.pubPublish(id, fields)
}
func (d *fakeDeps) PubRead(_ context.Context, id string, i int, off, n int64) ([]byte, int64, error) {
	if d.pubRead == nil {
		return nil, 0, errors.New("pas de lecture")
	}
	return d.pubRead(id, i)
}
func (d *fakeDeps) PubFilePath(string, int) (string, bool) { return "/x/f.mkv", true }
func (d *fakeDeps) Context(ctx context.Context) (*Context, error) {
	d.sawCtx(ctx, "Context")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if d.context == nil {
		return &Context{}, nil
	}
	return d.context()
}
func (d *fakeDeps) Fiche(ctx context.Context, jobID string, in FicheInput) (*Fiche, error) {
	d.sawCtx(ctx, "Fiche")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if d.fiche == nil {
		return &Fiche{}, nil
	}
	return d.fiche(jobID, in)
}

// Comme un vrai appel HTTP : un contexte coupé pendant l'appel le fait échouer.
func (d *fakeDeps) TMDBSearch(ctx context.Context, q string) ([]Work, error) {
	d.sawCtx(ctx, "TMDBSearch")
	if d.tmdbCtx != nil {
		return d.tmdbCtx(ctx, q)
	}
	if d.tmdb == nil {
		return nil, nil
	}
	res, err := d.tmdb(q)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return res, err
}
func (d *fakeDeps) Redo(ctx context.Context, name string, _ int64, _, _ string) (string, error) {
	d.sawCtx(ctx, "Redo")
	if d.redo == nil {
		return "", nil
	}
	return d.redo(name)
}
func (d *fakeDeps) RequestsFor(ctx context.Context, name string) (json.RawMessage, error) {
	d.sawCtx(ctx, "RequestsFor")
	if d.requests == nil {
		return nil, nil
	}
	return d.requests(name)
}
func (d *fakeDeps) Policy(ctx context.Context, q PolicyQuery) (*PolicyStop, error) {
	d.sawCtx(ctx, "Policy")
	if d.policy == nil {
		return nil, nil
	}
	return d.policy(q)
}
func (d *fakeDeps) MBDecide(_ context.Context, jobID string) (*musicbrainz.Result, error) {
	if d.mb == nil {
		return &Result0, nil
	}
	return d.mb(jobID)
}
func (d *fakeDeps) Prepared(key string) (*Prepared, bool) {
	if d.prepared == nil {
		return nil, false
	}
	return d.prepared(key)
}
func (d *fakeDeps) DropPrepared(key string) {
	d.mu.Lock()
	d.dropped = append(d.dropped, key)
	d.mu.Unlock()
}
func (d *fakeDeps) RememberedSeries(title string) *Work {
	if d.series == nil {
		return nil
	}
	return d.series(title)
}
func (d *fakeDeps) Journal(e journal.Event) {
	d.mu.Lock()
	d.events = append(d.events, e)
	d.mu.Unlock()
}
func (d *fakeDeps) HoldPublished(x time.Duration) {
	d.mu.Lock()
	d.holds = append(d.holds, x)
	d.mu.Unlock()
}
func (d *fakeDeps) MediaInfo(ctx context.Context, req mediainfo.Request) (string, error) {
	if d.mediainfo == nil {
		return "", nil
	}
	return d.mediainfo(ctx, req)
}

// Result0 : « album introuvable ».
var Result0 = musicbrainz.Result{Reason: "album introuvable sur MusicBrainz"}

func (d *fakeDeps) kinds() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]string{}
	for _, e := range d.events {
		out[e.Path] = e.Kind
	}
	return out
}

func waitDone(t *testing.T, e *Engine) *Run {
	t.Helper()
	for i := 0; i < 500; i++ {
		if r := e.State(); r != nil && r.State == StDone {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("le lot ne finit pas")
	return nil
}

func entryByPath(r *Run, p string) *Entry {
	for _, e := range r.Entries {
		if e.Path == p {
			return e
		}
	}
	return nil
}

func TestEngineSimpleDecisions(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{
		{Name: "Logiciel", Path: "/r/Logiciel", Exec: true, Size: 10},
		{Name: "Livre.epub", Path: "/r/Livre.epub", Size: 10},
		{Name: "Collection", Path: "/r/Collection", Video: true, Flat: true, Size: 10},
		{Name: "Enorme", Path: "/r/Enorme", Video: true, Size: 400 << 30},
		{Name: "Deja", Path: "/r/Deja", Video: true, Size: 10},
	}, last: map[string]journal.Event{"/r/Deja": {Kind: "batch_ignored", Detail: "écartée à la main"}}}
	e := New(d)
	r, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/Logiciel", "/r/Livre.epub", "/r/Collection", "/r/Enorme", "/r/Deja", "/r/Absente"}, Options: Options{Sim: true, Video: true, Cap: 300}})
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StRunning || r.Total != 4 {
		t.Fatalf("démarrage : %+v", r)
	}
	r = waitDone(t, e)
	want := map[string][2]string{
		"/r/Logiciel":   {"review", "contient un exécutable : jamais publié par un lot"},
		"/r/Livre.epub": {"review", "ni vidéo ni album (option « Vidéos et albums seulement »)"},
		"/r/Collection": {"review", "dossier sans fichier à sa racine (collection, plusieurs releases ?)"},
		"/r/Enorme":     {"review", "au-delà du plafond de 300 Gio : pas hachée"},
		"/r/Deja":       {"ignored", "écartée à la main"},
	}
	for p, w := range want {
		en := entryByPath(r, p)
		if en == nil || en.State != w[0] || en.Detail != w[1] {
			t.Errorf("%s : %+v, attendu %v", p, en, w)
		}
	}
	if entryByPath(r, "/r/Absente") != nil {
		t.Error("une release absente du disque ne doit pas entrer dans le lot")
	}
	k := d.kinds()
	if k["/r/Logiciel"] != "batch_review" || k["/r/Deja"] != "" {
		t.Errorf("journal : %v", k)
	}
	if r.Done != 4 {
		t.Errorf("done = %d (l'entrée ignorée n'est pas traitée)", r.Done)
	}
}

// Une release déjà sur V3X va dans « Déjà présent » même quand le lot ne la
// hacherait pas (collection, plafond, exécutable, ni vidéo ni album).
func TestEngineDuplicateBeforeReview(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{
		{Name: "Serie.COMPLETE", Path: "/r/Serie.COMPLETE", Video: true, Flat: true, Size: 10},
		{Name: "Enorme", Path: "/r/Enorme", Video: true, Size: 400 << 30},
		{Name: "Logiciel", Path: "/r/Logiciel", Exec: true, Size: 10},
		{Name: "Collection", Path: "/r/Collection", Video: true, Flat: true, Size: 10},
		{Name: "Panne", Path: "/r/Panne", Video: true, Flat: true, Size: 10},
	}}
	d.pubDup = func(path string) (*v3x.Match, error) {
		switch path {
		case "/r/Serie.COMPLETE", "/r/Enorme", "/r/Logiciel":
			return &v3x.Match{Kind: "exact", ID: "id" + path, Name: "Fiche"}, nil
		case "/r/Panne":
			return nil, &publish.SearchError{Why: "site muet"}
		}
		return nil, nil
	}
	e := New(d)
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/Serie.COMPLETE", "/r/Enorme", "/r/Logiciel", "/r/Collection", "/r/Panne"}, Options: Options{Sim: true, Video: true, Cap: 300}}); err != nil {
		t.Fatal(err)
	}
	r := waitDone(t, e)
	for _, p := range []string{"/r/Serie.COMPLETE", "/r/Enorme", "/r/Logiciel"} {
		if en := entryByPath(r, p); en == nil || en.State != "duplicate" || en.Detail != dupText(&v3x.Match{Kind: "exact", Name: "Fiche"}) {
			t.Errorf("%s : %+v, attendu duplicate", p, en)
		}
	}
	if en := entryByPath(r, "/r/Collection"); en == nil || en.State != "review" || en.Detail != "dossier sans fichier à sa racine (collection, plusieurs releases ?)" {
		t.Errorf("Collection : %+v", en)
	}
	if en := entryByPath(r, "/r/Panne"); en == nil || en.State != "error" || en.Detail != dupCheckFailed("site muet") {
		t.Errorf("Panne : %+v", en)
	}
	if len(d.noRetry) != 0 {
		t.Errorf("appels sans le Retry du lot : %v", d.noRetry)
	}
}

func TestEngineOneAtATime(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{{Name: "A", Path: "/r/A", Exec: true}}}
	e := New(d)
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A"}}); err != nil {
		t.Fatal(err)
	}
	// Le second démarrage pendant le premier est refusé (ou le premier a déjà fini : alors accepté).
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A"}}); err != nil && !errors.Is(err, ErrRunning) {
		t.Fatalf("erreur inattendue : %v", err)
	}
	waitDone(t, e)
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A"}}); err != nil {
		t.Fatalf("après la fin, un nouveau lot doit démarrer : %v", err)
	}
	waitDone(t, e)
}

// Une source vide (ou inconnue) est locale : le MediaInfo attend « local ».
func TestEngineSourceLocal(t *testing.T) {
	e := New(&fakeDeps{entries: []releases.Entry{{Name: "A", Path: "/r/A", Exec: true}}})
	if _, err := e.Start(Spec{Dir: "/r", Paths: []string{"/r/A"}}); err != nil {
		t.Fatal(err)
	}
	if r := waitDone(t, e); r.Source != "local" || e.State().Source != "local" {
		t.Fatalf("source %q, attendu local", e.State().Source)
	}
}

func TestEngineCapsAndStop(t *testing.T) {
	// Deux releases « publiées » par un faux chemin de publication : le plafond
	// en nombre arrête la seconde, et Stop arrête avant la troisième.
	jobs := map[string]*publish.Job{}
	var mu sync.Mutex
	d := &fakeDeps{entries: []releases.Entry{
		{Name: "A", Path: "/r/A", Video: true, Size: 5 << 30},
		{Name: "B", Path: "/r/B", Video: true, Size: 5 << 30},
		{Name: "C", Path: "/r/C", Video: true, Size: 5 << 30},
	}}
	d.pubStart = func(path string) (*publish.Job, error) {
		mu.Lock()
		defer mu.Unlock()
		j := &publish.Job{ID: "job-" + path, Path: path, Name: path[3:], Single: false, Total: 5 << 30, MainFile: 0, State: publish.StReady, Files: []publish.File{{Rel: "f.mkv", Size: 5 << 30, Video: true}}}
		jobs[j.ID] = j
		return j, nil
	}
	d.pubGet = func(id string) (*publish.Job, bool) {
		mu.Lock()
		defer mu.Unlock()
		j, ok := jobs[id]
		if !ok {
			return nil, false
		}
		c := *j
		return &c, true
	}
	d.pubPublish = func(id string, fields map[string]string) error {
		mu.Lock()
		defer mu.Unlock()
		jobs[id].State = publish.StDone
		jobs[id].Published = &v3x.Uploaded{ID: "fiche-" + id, Status: "active"}
		return nil
	}
	d.context = func() (*Context, error) {
		return &Context{Categories: []Category{{ID: "1", Name: "Films", Slug: "films", Children: []Category{{ID: "11", Name: "Film", Slug: "films-videos-film"}}}}}, nil
	}
	d.fiche = func(jobID string, in FicheInput) (*Fiche, error) {
		f := &Fiche{Title: "Titre", TmdbQuery: "Titre 2020", Presentation: "p", NFO: "n", Language: "VO"}
		f.Analysis.Title = "Titre"
		f.Category = &struct {
			ID   Text   `json:"id"`
			Slug string `json:"slug"`
		}{ID: "11", Slug: "films-videos-film"}
		return f, nil
	}
	d.tmdb = func(q string) ([]Work, error) {
		return []Work{{Type: "movie", ID: "7", Title: "Titre", Year: "2020"}}, nil
	}
	d.mediainfo = func(context.Context, mediainfo.Request) (string, error) { return "General\nFormat : Matroska", nil }
	e := New(d)
	e.pause = time.Millisecond // la pause de 7 s entre deux publications, raccourcie pour le test
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A", "/r/B", "/r/C"}, Options: Options{Max: 1}}); err != nil {
		t.Fatal(err)
	}
	r := waitDone(t, e)
	if a := entryByPath(r, "/r/A"); a.State != "published" || a.Detail != "publiée · Films ▸ Film · Titre (2020)" {
		t.Fatalf("A : %+v", a)
	}
	if b := entryByPath(r, "/r/B"); b.State != "pending" || b.Detail != "plafond de publications atteint" {
		t.Fatalf("B : %+v", b)
	}
	if r.Published != 1 || r.PublishedBytes != 5<<30 {
		t.Fatalf("compteurs : %+v", r)
	}

	// Plafond en volume : B passe (5 Gio), C attend le lot suivant (10 > 8).
	e2 := New(d)
	e2.pause = time.Millisecond
	if _, err := e2.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/B", "/r/C"}, Options: Options{MaxGiB: 8}}); err != nil {
		t.Fatal(err)
	}
	r = waitDone(t, e2)
	if c := entryByPath(r, "/r/C"); c.State != "pending" || c.Detail != "attend le lot suivant : dépasserait les 8 Gio publiés de ce lot" {
		t.Fatalf("C : %+v", c)
	}

	// Arrêt : pendant la pause après A, Stop ; B n'est pas traitée.
	e3 := New(d)
	e3.pause = 200 * time.Millisecond
	if _, err := e3.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A", "/r/B"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if r := e3.State(); r.Published == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	e3.Stop()
	r = waitDone(t, e3)
	if !r.Stopped || entryByPath(r, "/r/B").State != "pending" {
		t.Fatalf("arrêt : %+v", r)
	}
}

func TestEngineSeedLater(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{{Name: "A", Path: "/r/A", Exec: true}}}
	e := New(d)
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A"}, Options: Options{SeedLater: true}}); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.holds) < 2 || d.holds[0] != 5*time.Minute || d.holds[len(d.holds)-1] != 0 {
		t.Fatalf("bail : %v", d.holds)
	}
}

// Une release couverte par un torrent dont l'étiquette est à ne jamais publier
// (noHL) reste dans son état, hors du total, jamais traitée, même envoyée par
// la page ; la casse ne compte pas ; une étiquette d'un autre torrent sans
// l'étiquette n'y change rien ; rien au journal.
func TestEngineSkipTags(t *testing.T) {
	d := &fakeDeps{
		entries: []releases.Entry{
			{Name: "NoHL", Path: "/r/NoHL", Video: true, Size: 10},
			{Name: "Libre", Path: "/r/Libre", Exec: true, Size: 10},
			{Name: "Deja", Path: "/r/Deja", Video: true, Size: 10},
			{Name: "Publiee", Path: "/r/Publiee", Video: true, Size: 10},
		},
		last:     map[string]journal.Event{"/r/Deja": {Kind: "batch_review", Detail: "catégorie à choisir"}, "/r/Publiee": {Kind: "published", Detail: "publiée · Films ▸ Film"}},
		tags:     map[string][]string{"/r/NoHL": {"cross-seed", "NOHL", "V3X"}, "/r/Libre": {"V3X"}, "/r/Deja": {"Inactive", "LastSeed"}, "/r/Publiee": {"noHL"}},
		skipTags: map[string]bool{"nohl": true, "lastseed": true, "inactive": true},
	}
	e := New(d)
	r, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/NoHL", "/r/Libre", "/r/Deja", "/r/Publiee"}, Options: Options{Sim: true}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 1 {
		t.Fatalf("démarrage : total %d", r.Total)
	}
	// Les chemins des releases listées, pas ceux envoyés par la page.
	if strings.Join(d.tagsAsk, " ") != "/r/NoHL /r/Libre /r/Deja /r/Publiee" {
		t.Fatalf("chemins demandés à Tags : %q", d.tagsAsk)
	}
	r = waitDone(t, e)
	if en := entryByPath(r, "/r/NoHL"); en == nil || !en.Skipped || en.State != "pending" || en.Detail != "étiquette NOHL dans ton client : jamais publiée par un lot" || len(en.Tags) != 3 {
		t.Errorf("noHL : %+v", en)
	}
	// Déjà « à vérifier » au journal : l'état reste, le détail dit les étiquettes.
	if en := entryByPath(r, "/r/Deja"); en == nil || !en.Skipped || en.State != "review" || en.Detail != "étiquettes Inactive, LastSeed dans ton client : jamais publiée par un lot" {
		t.Errorf("déjà au journal : %+v", en)
	}
	// Déjà publiée : grisée aussi, mais son détail (la publication) reste.
	if en := entryByPath(r, "/r/Publiee"); en == nil || !en.Skipped || en.State != "published" || en.Detail != "publiée · Films ▸ Film" {
		t.Errorf("publiée : %+v", en)
	}
	if en := entryByPath(r, "/r/Libre"); en == nil || en.Skipped || en.State != "review" || len(en.Tags) != 1 || !strings.Contains(en.Detail, "exécutable") {
		t.Errorf("libre : %+v (traitée comme d'habitude)", en)
	}
	if k := d.kinds(); k["/r/NoHL"] != "" || k["/r/Deja"] != "" || k["/r/Libre"] != "batch_review" {
		t.Errorf("journal : %v (rien pour une écartée)", k)
	}
}

// Revue du 04/11/26 : sans étiquette à ne jamais publier, les clients ne sont
// pas lus au démarrage (comme avant) ; avec, un client dont les étiquettes
// manquent empêche le lot de partir, au lieu de publier à l'aveugle ce qu'il
// aurait écarté.
func TestEngineSkipTagsUnread(t *testing.T) {
	entries := []releases.Entry{{Name: "A", Path: "/r/A", Exec: true, Size: 10}}

	d := &fakeDeps{entries: entries, tagsErr: errors.New("ne doit pas être demandé")}
	e := New(d)
	if _, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A"}}); err != nil {
		t.Fatalf("sans étiquette réglée : %v", err)
	}
	waitDone(t, e)
	if d.tagsAsk != nil {
		t.Fatalf("étiquettes lues sans réglage : %v", d.tagsAsk)
	}

	refus := errors.New("Étiquettes à ne jamais publier : le client Seedbox ne répond pas, le lot ne part pas tant qu'on ne peut pas lire ses étiquettes")
	d = &fakeDeps{entries: entries, tagsErr: refus, skipTags: map[string]bool{"nohl": true}}
	e = New(d)
	if r, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/A"}}); err != refus || r != nil {
		t.Fatalf("client muet : %v, %+v", err, r)
	}
	if e.State() != nil || e.Running() {
		t.Fatal("un lot est parti sans les étiquettes d'un client")
	}
	if k := d.kinds(); len(k) != 0 {
		t.Errorf("journal : %v", k)
	}
}

func TestEngineClientTorrentNeverHashes(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{
		{Name: "Enorme", Path: "/r/Enorme", Video: true, Size: 400 << 30},
		{Name: "Fictive.Show.S01", Path: "/r/Fictive.Show.S01", Video: true, Size: 10},
	}}
	d.pubStart = func(path string) (*publish.Job, error) {
		return &publish.Job{ID: path, State: publish.StHashing}, nil
	}
	d.pubGet = func(id string) (*publish.Job, bool) {
		return &publish.Job{ID: id, State: publish.StError, Error: publish.NoClientTorrentText, NoClientTorrent: true}, true
	}
	e := New(d)
	if _, err := e.Start(Spec{Source: "local", Paths: []string{"/r/Enorme", "/r/Fictive.Show.S01"}, Options: Options{Sim: true, Video: true, Cap: 300, ClientTorrent: true}}); err != nil {
		t.Fatal(err)
	}
	r := waitDone(t, e)
	for _, p := range []string{"/r/Enorme", "/r/Fictive.Show.S01"} {
		en := entryByPath(r, p)
		if en == nil || en.State != "review" || en.Detail != publish.NoClientTorrentText {
			t.Errorf("%s : %+v", p, en)
		}
		d.mu.Lock()
		only := d.clientOnly[p]
		d.mu.Unlock()
		if !only {
			t.Errorf("%s : publication lancée sans interdire le hachage", p)
		}
	}
}

// Le lot est pour les dossiers qu'aucun client ne seede : une release seedée
// passe à « client », jamais hachée ni écrite au journal (sa recherche de
// doublon est comptée au total) ; une
// release déjà publiée ou ignorée garde son état ; sans client qui la seede,
// elle est traitée comme d'habitude.
func TestEngineSeededByClient(t *testing.T) {
	d := &fakeDeps{
		entries: []releases.Entry{
			{Name: "Fictive.Show.S01", Path: "/r/Fictive.Show.S01", Video: true, Size: 10},
			{Name: "Fictive.Film.2020", Path: "/r/Fictive.Film.2020", Exec: true, Size: 10},
			{Name: "Fictive.Publiee", Path: "/r/Fictive.Publiee", Video: true, Size: 10},
			{Name: "Fictive.Ignoree", Path: "/r/Fictive.Ignoree", Video: true, Size: 10},
		},
		last:   map[string]journal.Event{"/r/Fictive.Publiee": {Kind: "published", Detail: "publiée · Films ▸ Film"}, "/r/Fictive.Ignoree": {Kind: "batch_ignored", Detail: "pas envie"}},
		seeded: map[string]string{"/r/Fictive.Show.S01": "Seedbox", "/r/Fictive.Publiee": "Seedbox", "/r/Fictive.Ignoree": "PC"},
	}
	d.pubStart = func(path string) (*publish.Job, error) {
		return nil, errors.New("hachage interdit pour " + path)
	}
	e := New(d)
	r, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/Fictive.Show.S01", "/r/Fictive.Film.2020", "/r/Fictive.Publiee", "/r/Fictive.Ignoree"}, Options: Options{Sim: true}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 2 {
		t.Fatalf("démarrage : total %d", r.Total)
	}
	r = waitDone(t, e)
	if r.Done != 2 {
		t.Errorf("traitées : %d", r.Done)
	}
	if en := entryByPath(r, "/r/Fictive.Show.S01"); en == nil || en.State != "client" || en.Detail != "seedée par Seedbox : elle se publie depuis Cross-seed" || en.InClient != "Seedbox" {
		t.Errorf("seedée : %+v", en)
	}
	if en := entryByPath(r, "/r/Fictive.Publiee"); en == nil || en.State != "published" || en.Detail != "publiée · Films ▸ Film" || en.InClient != "Seedbox" {
		t.Errorf("publiée : %+v", en)
	}
	if en := entryByPath(r, "/r/Fictive.Ignoree"); en == nil || en.State != "ignored" || en.Detail != "pas envie" {
		t.Errorf("ignorée : %+v", en)
	}
	if en := entryByPath(r, "/r/Fictive.Film.2020"); en == nil || en.State != "review" || en.InClient != "" {
		t.Errorf("libre : %+v", en)
	}
	d.mu.Lock()
	_, started := d.clientOnly["/r/Fictive.Show.S01"]
	d.mu.Unlock()
	if started {
		t.Error("PubStart appelé pour une release seedée")
	}
	if k := d.kinds(); k["/r/Fictive.Show.S01"] != "" {
		t.Errorf("journal : %v (rien pour une seedée)", k)
	}
}

// Cross-seed (ClientTorrent) traite justement les releases que les clients
// seedent, et ne relit pas les clients pour cela.
func TestEngineSeededClientTorrent(t *testing.T) {
	d := &fakeDeps{
		entries:   []releases.Entry{{Name: "Fictive.Show.S01", Path: "/r/Fictive.Show.S01", Video: true, Size: 10}},
		seeded:    map[string]string{"/r/Fictive.Show.S01": "Seedbox"},
		seededErr: errors.New("ne doit pas être demandé"),
	}
	d.pubStart = func(path string) (*publish.Job, error) {
		return &publish.Job{ID: path, State: publish.StHashing}, nil
	}
	d.pubGet = func(id string) (*publish.Job, bool) {
		return &publish.Job{ID: id, State: publish.StError, Error: publish.NoClientTorrentText, NoClientTorrent: true}, true
	}
	e := New(d)
	r, err := e.Start(Spec{Source: "local", Paths: []string{"/r/Fictive.Show.S01"}, Options: Options{Sim: true, ClientTorrent: true}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 1 || d.seededAsk != nil {
		t.Fatalf("total %d, clients lus : %v", r.Total, d.seededAsk)
	}
	r = waitDone(t, e)
	if en := entryByPath(r, "/r/Fictive.Show.S01"); en == nil || en.State != "review" || en.InClient != "" {
		t.Errorf("Cross-seed : %+v", en)
	}
	d.mu.Lock()
	only := d.clientOnly["/r/Fictive.Show.S01"]
	d.mu.Unlock()
	if !only {
		t.Error("release de Cross-seed non traitée")
	}
}

// Un client qu'on ne peut pas lire arrête le lot : il ne hache pas ce qu'il ne
// peut pas écarter.
func TestEngineSeededUnread(t *testing.T) {
	refus := errors.New("Le client Seedbox ne répond pas : le lot ne part pas")
	d := &fakeDeps{entries: []releases.Entry{{Name: "Fictive.Show.S01", Path: "/r/Fictive.Show.S01", Exec: true, Size: 10}}, seededErr: refus}
	e := New(d)
	if r, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/Fictive.Show.S01"}}); err != refus || r != nil {
		t.Fatalf("client muet : %v, %+v", err, r)
	}
	if e.State() != nil || e.Running() {
		t.Fatal("un lot est parti sans connaître ce que les clients seedent")
	}
	if k := d.kinds(); len(k) != 0 {
		t.Errorf("journal : %v", k)
	}
}

// Cross-seed refait le crible : une release « déjà présente », « dans ton
// client » ou en erreur (sans erreur de lecture) repart du début, une fiche
// gardée reste prête, publiée et ignorée gardent leur état.
func TestEngineClientTorrentRedoes(t *testing.T) {
	d := &fakeDeps{
		entries: []releases.Entry{
			{Name: "Fictive.Dup", Path: "/r/Fictive.Dup", Video: true, Size: 10},
			{Name: "Fictive.Err", Path: "/r/Fictive.Err", Video: true, Size: 10},
			{Name: "Fictive.Cli", Path: "/r/Fictive.Cli", Video: true, Size: 10},
			{Name: "Fictive.Prete", Path: "/r/Fictive.Prete", Video: true, Size: 10},
			{Name: "Fictive.Publiee", Path: "/r/Fictive.Publiee", Video: true, Size: 10},
			{Name: "Fictive.Ignoree", Path: "/r/Fictive.Ignoree", Video: true, Size: 10},
			{Name: "Fictive.Illisible", Path: "/r/Fictive.Illisible", Video: true, Size: 10, Error: "illisible"},
		},
		last: map[string]journal.Event{
			"/r/Fictive.Dup":       {Kind: "batch_duplicate", Detail: "déjà présent"},
			"/r/Fictive.Err":       {Kind: "batch_error", Detail: "HTTP 502"},
			"/r/Fictive.Cli":       {Kind: "batch_error", Detail: "autre"},
			"/r/Fictive.Prete":     {Kind: "batch_ready", Detail: "prête"},
			"/r/Fictive.Publiee":   {Kind: "published", Detail: "publiée"},
			"/r/Fictive.Ignoree":   {Kind: "batch_ignored", Detail: "pas envie"},
			"/r/Fictive.Illisible": {Kind: "batch_error", Detail: "ancienne"},
		},
	}
	paths := []string{"/r/Fictive.Dup", "/r/Fictive.Err", "/r/Fictive.Cli", "/r/Fictive.Prete", "/r/Fictive.Publiee", "/r/Fictive.Ignoree", "/r/Fictive.Illisible"}
	r, err := New(d).Start(Spec{Source: "local", Paths: paths, Options: Options{Sim: true, ClientTorrent: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"/r/Fictive.Dup": "pending", "/r/Fictive.Err": "pending", "/r/Fictive.Cli": "pending", "/r/Fictive.Prete": "ready", "/r/Fictive.Publiee": "published", "/r/Fictive.Ignoree": "ignored", "/r/Fictive.Illisible": "error"}
	for p, st := range want {
		if en := entryByPath(r, p); en == nil || en.State != st {
			t.Errorf("%s : %+v, attendu %s", p, en, st)
		}
	}
	if r.Total != 4 {
		t.Errorf("total %d, attendu 4", r.Total)
	}
}

// Cross-seed : une reprise arrêtée parce que le torrent du client télécharge
// encore ou se vérifie va à « À vérifier » avec son message.
func TestEngineClientTorrentFolderBusy(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{{Name: "Fictive.Show.S01", Path: "/r/Fictive.Show.S01", Video: true, Size: 10}}}
	d.pubStart = func(path string) (*publish.Job, error) {
		return &publish.Job{ID: path, State: publish.StHashing}, nil
	}
	d.pubGet = func(id string) (*publish.Job, bool) {
		return &publish.Job{ID: id, State: publish.StError, Error: "Seedbox télécharge encore ce dossier", FolderBusy: true}, true
	}
	e := New(d)
	if _, err := e.Start(Spec{Source: "local", Paths: []string{"/r/Fictive.Show.S01"}, Options: Options{Sim: true, ClientTorrent: true}}); err != nil {
		t.Fatal(err)
	}
	r := waitDone(t, e)
	if en := entryByPath(r, "/r/Fictive.Show.S01"); en == nil || en.State != "review" || en.Detail != "Seedbox télécharge encore ce dossier" {
		t.Errorf("dossier occupé : %+v", en)
	}
}

// Une release seedée par un client n'est jamais hachée, mais son doublon est
// cherché : déjà sur V3X, elle passe à « Déjà présent » (journal compris) ;
// sinon, ou si la recherche échoue, elle reste « Dans ton client », sans
// ligne au journal.
func TestEngineSeededDuplicateCheck(t *testing.T) {
	d := &fakeDeps{
		entries: []releases.Entry{
			{Name: "Fictive.Dup", Path: "/r/Fictive.Dup", Video: true, Size: 10},
			{Name: "Fictive.Neuve", Path: "/r/Fictive.Neuve", Video: true, Size: 10},
			{Name: "Fictive.Panne", Path: "/r/Fictive.Panne", Video: true, Size: 10},
		},
		seeded: map[string]string{"/r/Fictive.Dup": "Seedbox", "/r/Fictive.Neuve": "Seedbox", "/r/Fictive.Panne": "PC"},
	}
	d.pubStart = func(path string) (*publish.Job, error) {
		return nil, errors.New("hachage interdit pour " + path)
	}
	d.pubDup = func(path string) (*v3x.Match, error) {
		switch path {
		case "/r/Fictive.Dup":
			return &v3x.Match{ID: "id-dup", Name: "Fictive.Dup"}, nil
		case "/r/Fictive.Panne":
			return nil, errors.New("V3X injoignable")
		}
		return nil, nil
	}
	e := New(d)
	r, err := e.Start(Spec{Dir: "/r", Source: "local", Paths: []string{"/r/Fictive.Dup", "/r/Fictive.Neuve", "/r/Fictive.Panne"}, Options: Options{Sim: true}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 3 {
		t.Fatalf("total %d", r.Total)
	}
	r = waitDone(t, e)
	if r.Done != 3 {
		t.Errorf("traitées : %d", r.Done)
	}
	if en := entryByPath(r, "/r/Fictive.Dup"); en == nil || en.State != "duplicate" || en.Detail != dupText(&v3x.Match{ID: "id-dup", Name: "Fictive.Dup"}) || en.InClient != "Seedbox" {
		t.Errorf("doublon : %+v", en)
	}
	for _, p := range []string{"/r/Fictive.Neuve", "/r/Fictive.Panne"} {
		if en := entryByPath(r, p); en == nil || en.State != "client" {
			t.Errorf("%s : %+v", p, en)
		}
	}
	k := d.kinds()
	if k["/r/Fictive.Dup"] != "batch_duplicate" || k["/r/Fictive.Neuve"] != "" || k["/r/Fictive.Panne"] != "" {
		t.Errorf("journal : %v", k)
	}
	d.mu.Lock()
	for p, only := range d.clientOnly {
		t.Errorf("PubStart appelé pour %s (%v)", p, only)
	}
	d.mu.Unlock()
}

func TestEngineClientTorrentDuplicateAfterReuse(t *testing.T) {
	d := &fakeDeps{entries: []releases.Entry{{Name: "Fictive.Film.2006.1080p-D3X.mkv", Path: "/r/Fictive.Film.2006.1080p-D3X.mkv", Video: true, Size: 10}}}
	d.pubStart = func(path string) (*publish.Job, error) {
		return &publish.Job{ID: path, State: publish.StHashing}, nil
	}
	d.pubGet = func(id string) (*publish.Job, bool) {
		return &publish.Job{ID: id, State: publish.StReady, Reused: true, Duplicate: &v3x.Match{Kind: "exact", ID: "fiche-1", Name: "Fictive.Film.2006.1080p-D3X"}}, true
	}
	e := New(d)
	if _, err := e.Start(Spec{Source: "local", Paths: []string{"/r/Fictive.Film.2006.1080p-D3X.mkv"}, Options: Options{Sim: true, ClientTorrent: true}}); err != nil {
		t.Fatal(err)
	}
	r := waitDone(t, e)
	en := entryByPath(r, "/r/Fictive.Film.2006.1080p-D3X.mkv")
	if en == nil || en.State != "duplicate" {
		t.Fatalf("doublon trouvé avec les empreintes du .torrent repris : %+v", en)
	}
}

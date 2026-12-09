package crossseed

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/V3x0rV3x/D3X/internal/bencode"
	"github.com/V3x0rV3x/D3X/internal/client"
	"github.com/V3x0rV3x/D3X/internal/config"
	"github.com/V3x0rV3x/D3X/internal/torrent"
)

func mkPadTorrent(name string, names []string, sizes []int64) []byte {
	const pl = int64(1 << 20)
	var list []bencode.Value
	var total int64
	for i, n := range names {
		list = append(list, bencode.Dict{"length": sizes[i], "path": []bencode.Value{[]byte(n)}})
		total += sizes[i]
		pad := int64(1000 + i)
		list = append(list, bencode.Dict{"length": pad, "attr": []byte("p"), "path": []bencode.Value{[]byte(".pad"), []byte(strings.Repeat("1", i+1))}})
		total += pad
	}
	info := bencode.Dict{"name": []byte(name), "piece length": pl, "files": list, "pieces": make([]byte, (total+pl-1)/pl*20)}
	b, _ := bencode.Encode(bencode.Dict{"announce": []byte("https://announce.v3x.club/pk/announce"), "info": info})
	return b
}

type fakeIndexClient struct {
	client.Client
	files   []torrent.File
	renames []client.Rename
}

func (f *fakeIndexClient) Kind() string { return "fake" }
func (f *fakeIndexClient) List(context.Context, []string) ([]client.Torrent, error) {
	return nil, nil
}
func (f *fakeIndexClient) Add(context.Context, string, []byte, client.AddOptions) error { return nil }
func (f *fakeIndexClient) Recheck(context.Context, string) error                        { return nil }
func (f *fakeIndexClient) RemoveKeepFiles(context.Context, string) error                { return nil }
func (f *fakeIndexClient) Files(context.Context, string) ([]torrent.File, int64, error) {
	return append([]torrent.File(nil), f.files...), 0, nil
}
func (f *fakeIndexClient) RenameFiles(_ context.Context, _ string, rs []client.Rename) error {
	for _, r := range rs {
		for i := range f.files {
			if f.files[i].Index == r.Index {
				f.files[i].Path = r.To
			}
		}
	}
	f.renames = append(f.renames, rs...)
	return nil
}

func runPadRename(t *testing.T, withPads bool) {
	isolatedConfig(t)
	oldWait, oldPoll := clientWait, clientPoll
	clientWait, clientPoll = time.Second, time.Millisecond
	defer func() { clientWait, clientPoll = oldWait, oldPoll }()

	raw := mkPadTorrent("Rel.Fictive", []string{"a.mkv", "b.nfo", "c.srt"}, []int64{3000, 20, 7})
	tt, err := torrent.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(tt.Files) != 3 || tt.Files[1].Index != 2 || tt.Files[2].Index != 4 {
		t.Fatalf("rangs du .torrent : %+v", tt.Files)
	}
	fc := &fakeIndexClient{}
	for i, f := range tt.Files {
		if withPads {
			fc.files = append(fc.files, torrent.File{Path: f.Path, Size: f.Size, Index: f.Index})
			fc.files = append(fc.files, torrent.File{Path: "Rel.Fictive/.pad/" + strings.Repeat("1", i+1), Size: int64(1000 + i), Index: f.Index + 1})
		} else {
			fc.files = append(fc.files, torrent.File{Path: f.Path, Size: f.Size, Index: i})
		}
	}
	want := []string{"Ma Copie/x.mkv", "Ma Copie/y.nfo", "Ma Copie/z.srt"}
	pairs := make([]client.Rename, len(tt.Files))
	for i, f := range tt.Files {
		pairs[i] = client.Rename{Index: f.Index, From: f.Path, To: want[i]}
	}
	e := &Engine{watches: map[string]*watch{}, final: map[string]WatchState{}}
	tg := Target{ID: "c1", Client: fc}
	if _, _, err := e.addAndRename(context.Background(), tg, config.Defaults(), "k", "id", raw, "/data", pairs, false); err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, f := range fc.files {
		got[f.Size] = f.Path
	}
	for i, f := range tt.Files {
		if got[f.Size] != want[i] {
			t.Errorf("fichier de %d octets : %q, attendu %q (renommages %+v)", f.Size, got[f.Size], want[i], fc.renames)
		}
	}
	for _, f := range fc.files {
		if f.Size >= 1000 && f.Size < 1003 && !strings.Contains(f.Path, ".pad/") {
			t.Errorf("bourrage renommé : %+v", f)
		}
	}
}

func TestRenameHybridPadIndexes(t *testing.T) { runPadRename(t, false) }

func TestRenamePadIndexesClientWithPads(t *testing.T) { runPadRename(t, true) }

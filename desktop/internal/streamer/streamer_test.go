package streamer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/dht/v2/krpc"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

func makeTestPiece(t *testing.T, ti storage.TorrentImpl, idx int, size int64) storage.PieceImpl {
	t.Helper()
	info := &metainfo.Info{
		PieceLength: size,
		Length:      size * 10,
		Pieces:      make([]byte, 20*10),
	}
	return ti.Piece(info.Piece(idx))
}

func TestRingStorageReadWriteComplete(t *testing.T) {
	const pieceSize = 1024
	rs := NewRingStorage(4 * pieceSize)
	defer rs.Close()

	var ih metainfo.Hash
	ih[0] = 1
	ti, err := rs.OpenTorrent(context.Background(), nil, ih)
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}

	p0 := makeTestPiece(t, ti, 0, pieceSize)
	if c := p0.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected initial incomplete+ok completion, got %+v", c)
	}

	// Read from unwritten piece must return io.EOF.
	buf := make([]byte, 16)
	if n, err := p0.ReadAt(buf, 0); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("expected (0, EOF) on missing piece, got (%d, %v)", n, err)
	}

	// Write in two chunks at different offsets.
	partA := bytes.Repeat([]byte("A"), 256)
	partB := bytes.Repeat([]byte("B"), 256)
	if n, err := p0.WriteAt(partA, 0); err != nil || n != len(partA) {
		t.Fatalf("WriteAt partA: (%d, %v)", n, err)
	}
	if n, err := p0.WriteAt(partB, 512); err != nil || n != len(partB) {
		t.Fatalf("WriteAt partB: (%d, %v)", n, err)
	}

	if got := rs.UsedBytes(); got != pieceSize {
		t.Fatalf("expected UsedBytes=%d, got %d", pieceSize, got)
	}

	// Read back chunks.
	out := make([]byte, 256)
	if n, err := p0.ReadAt(out, 512); err != nil || n != 256 || !bytes.Equal(out, partB) {
		t.Fatalf("ReadAt partB failed: (%d, %v)", n, err)
	}

	// Mark complete and verify.
	if err := p0.MarkComplete(); err != nil {
		t.Fatalf("MarkComplete: %v", err)
	}
	if c := p0.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected complete+ok, got %+v", c)
	}

	// Mark not complete drops the buffer and frees bytes.
	if err := p0.MarkNotComplete(); err != nil {
		t.Fatalf("MarkNotComplete: %v", err)
	}
	if c := p0.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected incomplete+ok after MarkNotComplete, got %+v", c)
	}
	if got := rs.UsedBytes(); got != 0 {
		t.Fatalf("expected UsedBytes=0 after MarkNotComplete, got %d", got)
	}
}

func TestRingStorageLRUEvictionAndPinning(t *testing.T) {
	const pieceSize = 1024
	const capBytes = 3 * pieceSize
	rs := NewRingStorage(capBytes)
	defer rs.Close()

	var ih metainfo.Hash
	ih[0] = 7
	ti, err := rs.OpenTorrent(context.Background(), nil, ih)
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}

	// Verify TorrentImpl.Capacity advertises capped storage to anacrolix/torrent.
	if ti.Capacity == nil {
		t.Fatal("expected TorrentImpl.Capacity to be set")
	}
	if capVal, capped := (*ti.Capacity)(); !capped || capVal != capBytes {
		t.Fatalf("unexpected Capacity: (%d, %v)", capVal, capped)
	}

	writePiece := func(idx int, b byte) storage.PieceImpl {
		p := makeTestPiece(t, ti, idx, pieceSize)
		data := bytes.Repeat([]byte{b}, pieceSize)
		if _, err := p.WriteAt(data, 0); err != nil {
			t.Fatalf("WriteAt(%d): %v", idx, err)
		}
		if err := p.MarkComplete(); err != nil {
			t.Fatalf("MarkComplete(%d): %v", idx, err)
		}
		return p
	}

	p0 := writePiece(0, 0x10)
	p1 := writePiece(1, 0x20)
	p2 := writePiece(2, 0x30)

	if rs.UsedBytes() != capBytes {
		t.Fatalf("expected UsedBytes=%d, got %d", capBytes, rs.UsedBytes())
	}

	// Read p0 so it becomes pinned (most-recently-read) and moves to front of LRU.
	// Order (front->back): p0, p2, p1.
	readBuf := make([]byte, 16)
	if _, err := p0.ReadAt(readBuf, 0); err != nil {
		t.Fatalf("ReadAt p0: %v", err)
	}

	// Write p3 -> must evict p1 (LRU), keeping p0 (pinned) and p2.
	p3 := writePiece(3, 0x40)
	if rs.UsedBytes() > capBytes {
		t.Fatalf("UsedBytes %d exceeded CapBytes %d", rs.UsedBytes(), capBytes)
	}
	if c := p1.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected LRU piece p1 to be evicted (incomplete), got %+v", c)
	}
	if n, err := p1.ReadAt(readBuf, 0); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("expected evicted piece p1 read to return EOF, got (%d, %v)", n, err)
	}
	if c := p0.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected pinned piece p0 to remain complete, got %+v", c)
	}
	if c := p2.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected p2 to remain complete, got %+v", c)
	}
	if c := p3.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected p3 to be complete, got %+v", c)
	}

	// Write p4 -> p2 is now LRU, p0 is still pinned -> p2 evicted.
	_ = writePiece(4, 0x50)
	if rs.UsedBytes() > capBytes {
		t.Fatalf("UsedBytes %d exceeded CapBytes %d", rs.UsedBytes(), capBytes)
	}
	if c := p2.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected p2 to be evicted, got %+v", c)
	}
	if c := p0.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected pinned p0 to remain complete, got %+v", c)
	}

	// Verify explicit PinPieces spares header/tail pieces during LRU eviction.
	rs.Reset()
	rs.PinPieces(ih, 0, 9)
	h0 := writePiece(0, 0xAA)
	t9 := writePiece(9, 0xBB)
	m1 := writePiece(1, 0xCC)
	// Capacity is 3 pieces; writing piece 2 must evict unpinned m1, preserving pinned h0 & t9.
	_ = writePiece(2, 0xDD)
	if c := m1.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected unpinned m1 to be evicted, got %+v", c)
	}
	if c := h0.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected pinned head piece 0 to stay complete, got %+v", c)
	}
	if c := t9.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected pinned tail piece 9 to stay complete, got %+v", c)
	}

	// Reset clears everything.
	rs.Reset()
	if rs.UsedBytes() != 0 {
		t.Fatalf("expected UsedBytes=0 after Reset, got %d", rs.UsedBytes())
	}
	if c := p0.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected p0 incomplete after Reset, got %+v", c)
	}
}

func TestRingStorageRejectsOversizedPiece(t *testing.T) {
	rs := NewRingStorage(512)
	defer rs.Close()

	var ih metainfo.Hash
	ti, _ := rs.OpenTorrent(context.Background(), nil, ih)
	p := makeTestPiece(t, ti, 0, 1024)
	if _, err := p.WriteAt(make([]byte, 1024), 0); !errors.Is(err, errPieceExceedsCap) {
		t.Fatalf("expected errPieceExceedsCap, got %v", err)
	}
	if rs.UsedBytes() != 0 {
		t.Fatalf("expected UsedBytes=0, got %d", rs.UsedBytes())
	}
}

func TestRingStorageDropTorrentIsolation(t *testing.T) {
	const pieceSize = 512
	rs := NewRingStorage(8 * pieceSize)
	defer rs.Close()

	var ihA, ihB metainfo.Hash
	ihA[0], ihB[0] = 0xAA, 0xBB

	tiA, _ := rs.OpenTorrent(context.Background(), nil, ihA)
	tiB, _ := rs.OpenTorrent(context.Background(), nil, ihB)

	pA := makeTestPiece(t, tiA, 0, pieceSize)
	pB := makeTestPiece(t, tiB, 0, pieceSize)
	_, _ = pA.WriteAt(bytes.Repeat([]byte{1}, pieceSize), 0)
	_, _ = pB.WriteAt(bytes.Repeat([]byte{2}, pieceSize), 0)

	if err := tiA.Close(); err != nil {
		t.Fatalf("tiA.Close: %v", err)
	}
	if rs.UsedBytes() != pieceSize {
		t.Fatalf("expected UsedBytes=%d after dropping A, got %d", pieceSize, rs.UsedBytes())
	}
	buf := make([]byte, 4)
	if _, err := pB.ReadAt(buf, 0); err != nil {
		t.Fatalf("expected B to remain readable, got %v", err)
	}
}

func TestRingStorageConcurrentAccess(t *testing.T) {
	const pieceSize = 256
	rs := NewRingStorage(4 * pieceSize)
	defer rs.Close()

	var ih metainfo.Hash
	ti, _ := rs.OpenTorrent(context.Background(), nil, ih)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			buf := make([]byte, pieceSize)
			for i := range 50 {
				idx := (id + i) % 10
				p := makeTestPiece(t, ti, idx, pieceSize)
				_, _ = p.WriteAt(bytes.Repeat([]byte{byte(idx)}, pieceSize), 0)
				_ = p.MarkComplete()
				_, _ = p.ReadAt(buf, 0)
				if used := rs.UsedBytes(); used > rs.CapBytes() {
					t.Errorf("UsedBytes %d > CapBytes %d", used, rs.CapBytes())
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestVideoFileDetectionAndSelection(t *testing.T) {
	videoCases := []string{
		"movie.mkv", "MOVIE.MP4", "clip.webm", "home.mov", "old.avi", "ios.m4v",
	}
	for _, name := range videoCases {
		if !isVideoFile(name) {
			t.Errorf("expected %q to be detected as video", name)
		}
	}

	nonVideoCases := []string{
		"readme.txt", "subs.srt", "cover.jpg", "sample.nfo", "archive.zip", "",
	}
	for _, name := range nonVideoCases {
		if isVideoFile(name) {
			t.Errorf("expected %q NOT to be detected as video", name)
		}
	}

	files := []FileInfo{
		{Index: 0, Name: "huge.iso", Length: 9000, IsVideo: false},
		{Index: 1, Name: "sample.mp4", Length: 200, IsVideo: true},
		{Index: 2, Name: "feature.mkv", Length: 5000, IsVideo: true},
		{Index: 3, Name: "trailer.webm", Length: 400, IsVideo: true},
	}
	if got := selectBestFile(files); got != 2 {
		t.Fatalf("expected largest video file index 2, got %d", got)
	}

	// Fallback to largest file when no video file is present.
	nonVideos := []FileInfo{
		{Index: 0, Name: "a.bin", Length: 100, IsVideo: false},
		{Index: 1, Name: "b.bin", Length: 500, IsVideo: false},
	}
	if got := selectBestFile(nonVideos); got != 1 {
		t.Fatalf("expected fallback index 1, got %d", got)
	}

	if got := selectBestFile(nil); got != -1 {
		t.Fatalf("expected -1 for empty file slice, got %d", got)
	}
}

func TestParseVTTAndCueAt(t *testing.T) {
	vtt := "\uFEFFWEBVTT\r\n" +
		"\r\n" +
		"NOTE This is a comment\r\n" +
		"that spans two lines\r\n" +
		"\r\n" +
		"STYLE\r\n" +
		"::cue { color: yellow; }\r\n" +
		"\r\n" +
		"intro\r\n" +
		"00:01.500 --> 00:04.000 align:start\r\n" +
		"<i>Hello</i> <b>world</b>!\r\n" +
		"<i>   </i>\r\n" +
		"Second line &amp; more\r\n" +
		"\r\n" +
		"00:00:03.000 --> 00:00:06.500\r\n" +
		"<v Alice>Overlap cue</v>\r\n" +
		"\r\n" +
		"00:00:10.000 --> 00:00:15.000\r\n" +
		"<c.cyan>Long cue</c>\r\n" +
		"\r\n" +
		"00:00:11.000 --> 00:00:12.000\r\n" +
		"Short inner cue\r\n" +
		"\r\n" +
		"00:00:14.000 --> 00:00:14.500\r\n" +
		"Near end\r\n"

	track := ParseVTT(vtt)
	if len(track.Cues) != 5 {
		t.Fatalf("expected 5 cues, got %d: %+v", len(track.Cues), track.Cues)
	}

	checks := []struct {
		at   time.Duration
		want string
	}{
		{0, ""},
		{1499 * time.Millisecond, ""},
		{1500 * time.Millisecond, "Hello world!\nSecond line & more"},
		{2999 * time.Millisecond, "Hello world!\nSecond line & more"},
		{3000 * time.Millisecond, "Hello world!\nSecond line & more\nOverlap cue"},
		{4000 * time.Millisecond, "Overlap cue"},
		{6500 * time.Millisecond, ""},
		{10500 * time.Millisecond, "Long cue"},
		{11500 * time.Millisecond, "Long cue\nShort inner cue"},
		{13000 * time.Millisecond, "Long cue"},
		{14250 * time.Millisecond, "Long cue\nNear end"},
		{15000 * time.Millisecond, ""},
	}
	for _, tc := range checks {
		if got := track.CueAt(tc.at); got != tc.want {
			t.Errorf("CueAt(%v) = %q, want %q", tc.at, got, tc.want)
		}
	}
}

func TestParseSRT(t *testing.T) {
	srt := "1\n" +
		"00:01:02,500 --> 00:01:05,250\n" +
		"<font color=\"#ffff00\">SRT line 1</font>\n" +
		"SRT line 2\n" +
		"\n" +
		"2\n" +
		"00:02:00,000 --> 00:02:01,5\n" +
		"<b>Bye</b>\n" +
		"\n" +
		"3\n" +
		"00:03:00,000 --> 00:02:59,000\n" +
		"Invalid reversed range\n"

	track := ParseVTT(srt)
	if len(track.Cues) != 2 {
		t.Fatalf("expected 2 valid cues, got %d: %+v", len(track.Cues), track.Cues)
	}
	if got := track.CueAt(63 * time.Second); got != "SRT line 1\nSRT line 2" {
		t.Fatalf("unexpected cue at 63s: %q", got)
	}
	if got := track.CueAt(2*time.Minute + 400*time.Millisecond); got != "Bye" {
		t.Fatalf("unexpected cue at 2m0.4s: %q", got)
	}
	if got := track.CueAt(2*time.Minute + 1500*time.Millisecond); got != "" {
		t.Fatalf("expected empty cue at exact end, got %q", got)
	}

	var nilTrack *Track
	if got := nilTrack.CueAt(time.Second); got != "" {
		t.Fatalf("expected empty string from nil track, got %q", got)
	}
}

func TestEngineLifecycle(t *testing.T) {
	eng, err := New(Options{
		RingBufferBytes:    8 << 20,
		MaxPeersPerTorrent: 10,
		ReadaheadBytes:     2 << 20,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if eng.Active() != nil {
		t.Fatal("expected Active() to be nil initially")
	}

	// Unknown session should return 404 from local HTTP server.
	resp, err := http.Get(fmt.Sprintf("%s/stream/nonexistent/raw", eng.baseURL))
	if err != nil {
		t.Fatalf("GET unknown session: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}

	// Empty / invalid magnet returns error cleanly.
	if _, err := eng.StartMagnet(context.Background(), "   ", "empty"); err == nil {
		t.Fatal("expected error for empty magnet URI")
	}

	// Stop when idle is safe.
	eng.Stop()

	// Close is idempotent.
	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := eng.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

type fakeReadaheadSeeker struct {
	*bytes.Reader
	history []int64
}

func (f *fakeReadaheadSeeker) SetReadahead(n int64) {
	f.history = append(f.history, n)
}

func TestAdaptiveReadaheadReader(t *testing.T) {
	const (
		initial = 2 << 20
		steady  = 8 << 20
		ramp    = 1 << 20
	)
	data := make([]byte, 6<<20)
	fake := &fakeReadaheadSeeker{Reader: bytes.NewReader(data)}
	ar := newAdaptiveReadaheadReader(fake, initial, steady, ramp)

	if len(fake.history) != 1 || fake.history[0] != initial {
		t.Fatalf("initial SetReadahead history = %v, want [%d]", fake.history, initial)
	}

	// Reading less than ramp threshold keeps tight initial window.
	buf := make([]byte, 512<<10)
	if _, err := ar.Read(buf); err != nil {
		t.Fatalf("Read 1: %v", err)
	}
	if len(fake.history) != 1 {
		t.Fatalf("expected no ramp yet, history = %v", fake.history)
	}

	// Crossing ramp threshold widens to steady-state readahead.
	if _, err := ar.Read(buf); err != nil {
		t.Fatalf("Read 2: %v", err)
	}
	if len(fake.history) != 2 || fake.history[1] != steady {
		t.Fatalf("expected ramp to %d, history = %v", steady, fake.history)
	}

	// Large seek (> 2 MiB) narrows back to initial for snappy seek fill.
	if _, err := ar.Seek(4<<20, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	if len(fake.history) != 3 || fake.history[2] != initial {
		t.Fatalf("expected narrow to %d after seek, history = %v", initial, fake.history)
	}

	// Steady reads after seek widen back to steady again.
	big := make([]byte, ramp)
	if _, err := ar.Read(big); err != nil {
		t.Fatalf("Read after seek: %v", err)
	}
	if len(fake.history) != 4 || fake.history[3] != steady {
		t.Fatalf("expected re-ramp to %d after seek reads, history = %v", steady, fake.history)
	}
}

type fakeDHTServer struct {
	torrent.DhtServer
	nodes []krpc.NodeInfo
}

func (f fakeDHTServer) Nodes() []krpc.NodeInfo { return f.nodes }

func TestDHTNodeCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "dht_nodes.json")

	// Missing file returns nil without error.
	if got := loadCachedDHTAddrs(cachePath); len(got) != 0 {
		t.Fatalf("expected empty addrs for missing file, got %d", len(got))
	}

	srv := fakeDHTServer{
		nodes: []krpc.NodeInfo{
			{Addr: krpc.NodeAddr{IP: net.ParseIP("127.0.0.1"), Port: 6881}}, // loopback ignored
			{Addr: krpc.NodeAddr{IP: net.ParseIP("8.8.8.8"), Port: 6881}},
			{Addr: krpc.NodeAddr{IP: net.ParseIP("8.8.8.8"), Port: 6881}}, // duplicate ignored
			{Addr: krpc.NodeAddr{IP: net.ParseIP("1.1.1.1"), Port: 51413}},
			{Addr: krpc.NodeAddr{IP: net.ParseIP("2001:4860::1"), Port: 6881}}, // IPv6 ignored
		},
	}
	if err := saveCachedDHTNodes(cachePath, []torrent.DhtServer{srv}); err != nil {
		t.Fatalf("saveCachedDHTNodes: %v", err)
	}

	loaded := loadCachedDHTAddrs(cachePath)
	if len(loaded) != 2 {
		t.Fatalf("expected 2 valid IPv4 cached nodes, got %d (%v)", len(loaded), loaded)
	}

	// Corrupt file fails safely to empty slice.
	if err := os.WriteFile(cachePath, []byte("{bad json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if got := loadCachedDHTAddrs(cachePath); len(got) != 0 {
		t.Fatalf("expected empty addrs for corrupt file, got %d", len(got))
	}
}

func testHash(b byte) metainfo.Hash {
	var ih metainfo.Hash
	for i := range ih {
		ih[i] = b
	}
	return ih
}

func TestDiskCacheStoragePersistenceAndResume(t *testing.T) {
	dir := t.TempDir()
	const pieceSize = 1024
	const totalSize = 4 * pieceSize

	info := &metainfo.Info{
		Name:        "SampleMovie",
		PieceLength: pieceSize,
		Pieces:      make([]byte, 20*4),
		Files: []metainfo.FileInfo{
			{Length: 2500, Path: []string{"movie.mp4"}},
			{Length: totalSize - 2500, Path: []string{"sub", "subs.srt"}},
		},
	}
	ih := testHash(0xab)

	ds, err := NewDiskCacheStorage(dir, 16<<20)
	if err != nil {
		t.Fatalf("NewDiskCacheStorage: %v", err)
	}
	ti, err := ds.OpenTorrent(context.Background(), info, ih)
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}

	// Write piece 0 and piece 2 (piece 2 spans across movie.mp4 and sub/subs.srt!).
	data0 := bytes.Repeat([]byte("A"), pieceSize)
	data2 := bytes.Repeat([]byte("C"), pieceSize)

	p0 := ti.Piece(info.Piece(0))
	p1 := ti.Piece(info.Piece(1))
	p2 := ti.Piece(info.Piece(2))

	if n, err := p0.WriteAt(data0, 0); err != nil || n != pieceSize {
		t.Fatalf("WriteAt p0: (%d, %v)", n, err)
	}
	if err := p0.MarkComplete(); err != nil {
		t.Fatalf("MarkComplete p0: %v", err)
	}
	if n, err := p2.WriteAt(data2, 0); err != nil || n != pieceSize {
		t.Fatalf("WriteAt p2: (%d, %v)", n, err)
	}
	if err := p2.MarkComplete(); err != nil {
		t.Fatalf("MarkComplete p2: %v", err)
	}

	// Unwritten piece 1 is inside a sparse hole (movie.mp4 extended by piece 2),
	// so Completion must be false (tracked by pieces.bin) and reads return zeros or EOF.
	if c := p1.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected p1 incomplete, got %+v", c)
	}
	buf := make([]byte, 64)
	if n, err := p1.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected ReadAt error on sparse hole: (%d, %v)", n, err)
	} else if n > 0 && !bytes.Equal(buf[:n], make([]byte, n)) {
		t.Fatalf("expected zeros in sparse hole, got non-zero bytes")
	}

	// MarkComplete then MarkNotComplete on piece 3 should persist as incomplete.
	p3 := ti.Piece(info.Piece(3))
	_, _ = p3.WriteAt(bytes.Repeat([]byte("D"), pieceSize), 0)
	_ = p3.MarkComplete()
	_ = p3.MarkNotComplete()

	if err := ti.Close(); err != nil {
		t.Fatalf("ti.Close: %v", err)
	}
	if err := ds.Close(); err != nil {
		t.Fatalf("ds.Close: %v", err)
	}

	// Reopen a fresh DiskCacheStorage on the same directory.
	ds2, err := NewDiskCacheStorage(dir, 16<<20)
	if err != nil {
		t.Fatalf("reopen NewDiskCacheStorage: %v", err)
	}
	defer ds2.Close()

	// Verify DiskBytes reconciled from pieces.bin (2 complete pieces = 2*pieceSize).
	meta, ok := ds2.Get(ih.HexString())
	if !ok {
		t.Fatal("expected item in reopened index")
	}
	if meta.DiskBytes != 2*pieceSize {
		t.Fatalf("expected DiskBytes=%d after reopen, got %d", 2*pieceSize, meta.DiskBytes)
	}

	ti2, err := ds2.OpenTorrent(context.Background(), info, ih)
	if err != nil {
		t.Fatalf("reopen OpenTorrent: %v", err)
	}
	defer ti2.Close()

	rp0 := ti2.Piece(info.Piece(0))
	rp1 := ti2.Piece(info.Piece(1))
	rp2 := ti2.Piece(info.Piece(2))
	rp3 := ti2.Piece(info.Piece(3))

	if c := rp0.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected p0 complete after reopen, got %+v", c)
	}
	if c := rp1.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected p1 incomplete after reopen, got %+v", c)
	}
	if c := rp2.Completion(); !c.Ok || !c.Complete {
		t.Fatalf("expected p2 complete after reopen, got %+v", c)
	}
	if c := rp3.Completion(); !c.Ok || c.Complete {
		t.Fatalf("expected p3 incomplete after reopen, got %+v", c)
	}

	got0 := make([]byte, pieceSize)
	if n, err := rp0.ReadAt(got0, 0); err != nil || n != pieceSize || !bytes.Equal(got0, data0) {
		t.Fatalf("read p0 after reopen failed: n=%d err=%v", n, err)
	}
	got2 := make([]byte, pieceSize)
	if n, err := rp2.ReadAt(got2, 0); err != nil || n != pieceSize || !bytes.Equal(got2, data2) {
		t.Fatalf("read p2 (cross-file) after reopen failed: n=%d err=%v", n, err)
	}

	// Verify sanitizeRelPath blocks path traversal.
	for _, bad := range []string{"../etc/passwd", "a/../../b", ".."} {
		if _, err := sanitizeRelPath(bad); err == nil {
			t.Errorf("expected sanitizeRelPath(%q) to fail", bad)
		}
	}
	if got, err := sanitizeRelPath("folder\\movie.mp4"); err != nil || got != "folder/movie.mp4" {
		t.Errorf("unexpected sanitizeRelPath result: (%q, %v)", got, err)
	}
}

func TestDiskCacheStorageLRUEviction(t *testing.T) {
	dir := t.TempDir()
	// Cap fits 2 items of 100 bytes each (200 bytes unpinned).
	ds, err := NewDiskCacheStorage(dir, 200)
	if err != nil {
		t.Fatalf("NewDiskCacheStorage: %v", err)
	}
	defer ds.Close()

	base := time.Now().Add(-1 * time.Hour)
	seed := func(b byte, size int64, pinned bool, age time.Duration) string {
		ih := testHash(b).HexString()
		if err := os.MkdirAll(filepath.Join(dir, ih, cacheDataDirName), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", ih, err)
		}
		ds.UpsertMeta(CacheMeta{
			InfoHash:      ih,
			Title:         fmt.Sprintf("item-%x", b),
			DiskBytes:     size,
			Pinned:        pinned,
			LastWatchedAt: base.Add(age),
		})
		return ih
	}

	ihPinned := seed(0x01, 500, true, 1*time.Minute)  // oldest, HUGE, but pinned -> NEVER evicted
	ihOldest := seed(0x02, 100, false, 2*time.Minute) // oldest unpinned -> evicted first
	ihMid := seed(0x03, 100, false, 3*time.Minute)
	ihActive := seed(0x04, 100, false, 4*time.Minute) // excluded (active) -> NEVER evicted

	// Total unpinned = 300 > 200 -> evict ihOldest, leaving ihPinned, ihMid, ihActive.
	ds.EnforceCap(ihActive)

	if _, ok := ds.Get(ihPinned); !ok {
		t.Fatal("pinned item must never be evicted")
	}
	if _, ok := ds.Get(ihOldest); ok {
		t.Fatal("expected oldest unpinned item to be evicted")
	}
	if _, err := os.Stat(filepath.Join(dir, ihOldest)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected evicted directory to be removed, stat err=%v", err)
	}
	if _, ok := ds.Get(ihMid); !ok {
		t.Fatal("expected mid item to survive eviction")
	}
	if _, ok := ds.Get(ihActive); !ok {
		t.Fatal("expected active excluded item to survive eviction")
	}

	// Now lower cap to 50 bytes, still excluding ihActive: ihMid must be evicted,
	// ihActive and ihPinned must survive!
	ds.SetCapBytes(50)
	ds.EnforceCap(ihActive)
	if _, ok := ds.Get(ihMid); ok {
		t.Fatal("expected ihMid to be evicted under tighter cap")
	}
	if _, ok := ds.Get(ihActive); !ok {
		t.Fatal("expected excluded active item to survive even when exceeding cap alone")
	}
	if _, ok := ds.Get(ihPinned); !ok {
		t.Fatal("expected pinned item to survive even when cap is 50")
	}
}

func TestEngineStartLocalFileOfflineRange(t *testing.T) {
	cacheDir := t.TempDir()
	eng, err := New(Options{
		CacheDir:           cacheDir,
		CacheMaxBytes:      10 << 20,
		MaxPeersPerTorrent: 10,
		ReadaheadBytes:     2 << 20,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer eng.Close()

	ih := testHash(0xde).HexString()
	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!!")
	relPath := "offline/feature.mp4"
	absPath := filepath.Join(cacheDir, ih, cacheDataDirName, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(absPath, payload, 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}

	meta := eng.diskCache.UpsertMeta(CacheMeta{
		InfoHash:       ih,
		Title:          "Offline Movie",
		Kind:           "movie",
		MediaID:        42,
		FileName:       "feature.mp4",
		FileRelPath:    relPath,
		FileIndex:      0,
		FileLength:     int64(len(payload)),
		BytesCompleted: int64(len(payload)),
		DiskBytes:      int64(len(payload)),
	})
	if !meta.Complete() || meta.Percent() != 100 {
		t.Fatalf("expected Complete=true, Percent=100, got %v / %v", meta.Complete(), meta.Percent())
	}

	sess, err := eng.StartLocalFile(context.Background(), ih)
	if err != nil {
		t.Fatalf("StartLocalFile: %v", err)
	}
	if err := sess.WaitPlayable(context.Background()); err != nil {
		t.Fatalf("WaitPlayable offline: %v", err)
	}

	st := sess.Stats()
	if st.State != "streaming" || !st.Ready || st.BufferPercent != 100 || st.DownloadedBytes != int64(len(payload)) {
		t.Fatalf("unexpected local session stats: %+v", st)
	}
	if st.FileName != "feature.mp4" || st.FileLength != int64(len(payload)) {
		t.Fatalf("unexpected file metadata in stats: %+v", st)
	}

	// Verify 206 Partial Content Range request works offline.
	req, err := http.NewRequest(http.MethodGet, sess.StreamURL(false), nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Range", "bytes=10-25")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do range request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("expected Content-Type video/mp4, got %q", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	want := payload[10:26]
	if !bytes.Equal(body, want) {
		t.Fatalf("range body = %q, want %q", body, want)
	}

	// Incomplete item without magnet returns a descriptive error.
	ihInc := testHash(0xee).HexString()
	incPath := filepath.Join(cacheDir, ihInc, cacheDataDirName, "partial.mp4")
	_ = os.MkdirAll(filepath.Dir(incPath), 0o755)
	_ = os.WriteFile(incPath, payload[:10], 0o644)
	eng.diskCache.UpsertMeta(CacheMeta{
		InfoHash:       ihInc,
		Title:          "Partial",
		FileName:       "partial.mp4",
		FileRelPath:    "partial.mp4",
		FileLength:     100,
		BytesCompleted: 10,
		DiskBytes:      10,
	})
	if _, err := eng.StartLocalFile(context.Background(), ihInc); err == nil {
		t.Fatal("expected error for incomplete cached item without magnet URI")
	}
}

func TestEngineCacheManagement(t *testing.T) {
	// RAM-only engine management methods are safe no-ops.
	ramEng, err := New(Options{RingBufferBytes: 4 << 20})
	if err != nil {
		t.Fatalf("New RAM engine: %v", err)
	}
	defer ramEng.Close()
	if s := ramEng.CacheSummary(); s.Enabled || s.ItemCount != 0 {
		t.Fatalf("expected disabled CacheSummary on RAM engine, got %+v", s)
	}
	if list := ramEng.ListCache(); len(list) != 0 {
		t.Fatalf("expected empty ListCache on RAM engine, got %v", list)
	}
	ramEng.SetCacheCapBytes(1024)
	ramEng.SaveResume("abc", time.Minute)
	if err := ramEng.ClearCache(); err != nil {
		t.Fatalf("ClearCache RAM: %v", err)
	}
	if err := ramEng.DeleteCacheItem(testHash(1).HexString()); err != nil {
		t.Fatalf("DeleteCacheItem RAM: %v", err)
	}

	// Disk-cached engine tests.
	cacheDir := t.TempDir()
	eng, err := New(Options{
		CacheDir:      cacheDir,
		CacheMaxBytes: 1000,
	})
	if err != nil {
		t.Fatalf("New disk engine: %v", err)
	}
	defer eng.Close()

	base := time.Now().Add(-30 * time.Minute)
	seedItem := func(b byte, size int64, age time.Duration) string {
		ih := testHash(b).HexString()
		p := filepath.Join(cacheDir, ih, cacheDataDirName, "v.mp4")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, bytes.Repeat([]byte{b}, int(size)), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		eng.diskCache.UpsertMeta(CacheMeta{
			InfoHash:       ih,
			Title:          fmt.Sprintf("Movie %x", b),
			FileName:       "v.mp4",
			FileRelPath:    "v.mp4",
			FileLength:     size,
			BytesCompleted: size,
			DiskBytes:      size,
			LastWatchedAt:  base.Add(age),
		})
		return ih
	}

	ih1 := seedItem(0x11, 200, 1*time.Minute)
	ih2 := seedItem(0x22, 200, 2*time.Minute)
	ih3 := seedItem(0x33, 200, 3*time.Minute)

	// Start ih3 as active local session.
	if _, err := eng.StartLocalFile(context.Background(), ih3); err != nil {
		t.Fatalf("StartLocalFile ih3: %v", err)
	}

	// Pin ih1 and save resume position.
	if err := eng.SetPinned(ih1, true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}
	eng.SaveResume(ih2, 123*time.Second)

	// Summary reflects total 600 bytes, 200 pinned, 3 items.
	sum := eng.CacheSummary()
	if !sum.Enabled || sum.UsedBytes != 600 || sum.PinnedBytes != 200 || sum.ItemCount != 3 {
		t.Fatalf("unexpected CacheSummary: %+v", sum)
	}

	// ListCache sorted by LastWatchedAt desc (ih2 touched last by SaveResume, ih3 by StartLocalFile, ih1 oldest).
	list := eng.ListCache()
	if len(list) != 3 || list[0].InfoHash != ih2 || list[1].InfoHash != ih3 || list[2].InfoHash != ih1 {
		t.Fatalf("unexpected ListCache order: %+v", list)
	}
	if list[0].ResumeSeconds < 122 || list[0].ResumeSeconds > 124 {
		t.Fatalf("unexpected ResumeSeconds: %v", list[0].ResumeSeconds)
	}

	// ClearCache removes unpinned non-active (ih2), keeping pinned (ih1) and active (ih3).
	if err := eng.ClearCache(); err != nil {
		t.Fatalf("ClearCache: %v", err)
	}
	if _, ok := eng.diskCache.Get(ih2); ok {
		t.Fatal("expected ih2 deleted by ClearCache")
	}
	if _, ok := eng.diskCache.Get(ih1); !ok {
		t.Fatal("expected pinned ih1 kept by ClearCache")
	}
	if _, ok := eng.diskCache.Get(ih3); !ok {
		t.Fatal("expected active ih3 kept by ClearCache")
	}

	// Re-add ih2 and test SetCacheCapBytes triggers immediate LRU eviction.
	ih2 = seedItem(0x22, 200, 2*time.Minute)
	eng.SetCacheCapBytes(100) // active ih3 (200) alone exceeds 100 -> evict ih2, keep ih1 (pinned) & ih3 (active)
	if _, ok := eng.diskCache.Get(ih2); ok {
		t.Fatal("expected ih2 evicted by SetCacheCapBytes")
	}
	if _, ok := eng.diskCache.Get(ih1); !ok {
		t.Fatal("expected pinned ih1 preserved by SetCacheCapBytes")
	}
	if _, ok := eng.diskCache.Get(ih3); !ok {
		t.Fatal("expected active ih3 preserved by SetCacheCapBytes")
	}

	// DeleteCacheItem stops active session and removes item from disk & index.
	if err := eng.DeleteCacheItem(ih3); err != nil {
		t.Fatalf("DeleteCacheItem(active): %v", err)
	}
	if eng.Active() != nil {
		t.Fatal("expected Active() to be nil after deleting active item")
	}
	if _, ok := eng.diskCache.Get(ih3); ok {
		t.Fatal("expected ih3 removed from index")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, ih3)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ih3 directory deleted, err=%v", err)
	}

	// Verify CacheMeta.Percent handles zero length safely.
	if (CacheMeta{}).Percent() != 0 {
		t.Fatal("expected 0 percent for empty CacheMeta")
	}
}

func TestIsSubtitleFile(t *testing.T) {
	yes := []string{"a.vtt", "movie.VTT", "sub.srt", "EN.SRT", "anime.ass", "ep01.ASS", "legacy.ssa", "track.SSA", "dir/sub.ass"}
	for _, p := range yes {
		if !IsSubtitleFile(p) {
			t.Errorf("expected IsSubtitleFile(%q) = true", p)
		}
	}
	no := []string{"video.mkv", "subs.sub", "readme.txt", "notes.idx", "movie.mp4", "", "noext"}
	for _, p := range no {
		if IsSubtitleFile(p) {
			t.Errorf("expected IsSubtitleFile(%q) = false", p)
		}
	}
}

func TestParseSubtitleASSAndFile(t *testing.T) {
	ass := "\uFEFF[Script Info]\r\n" +
		"Title: Test\r\n" +
		"\r\n" +
		"[V4+ Styles]\r\n" +
		"Format: Name, Fontname, Fontsize\r\n" +
		"Style: Default,Arial,20\r\n" +
		"\r\n" +
		"[Events]\r\n" +
		"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\r\n" +
		"Comment: 0,0:00:00.00,0:00:05.00,Default,,0,0,0,,Should be ignored\r\n" +
		"Dialogue: 0,0:00:05.00,0:00:08.50,Default,,0,0,0,,{\\i1}Late{\\i0}, yes, indeed!\r\n" +
		"Dialogue: 0,0:00:01.25,0:00:03.75,Default,,0,0,0,,{\\pos(320,240)}First\\NSecond\\hLine\r\n" +
		"Dialogue: 0,0:00:02.00,0:00:04.00,Default,,0,0,0,,{\\alpha&HFF&}   \r\n" +
		"Dialogue: 0,0:00:09.00,0:00:09.00,Default,,0,0,0,,Zero duration\r\n" +
		"Dialogue: 0,0:00:10.00,0:00:12.00,Default,,0,0,0,,Lower\\nbreak\r\n"

	track := ParseSubtitle("episode.ass", ass)
	if len(track.Cues) != 3 {
		t.Fatalf("expected 3 ASS cues, got %d: %+v", len(track.Cues), track.Cues)
	}
	if got := track.CueAt(1250 * time.Millisecond); got != "First\nSecond Line" {
		t.Fatalf("CueAt(1.25s) = %q, want %q", got, "First\nSecond Line")
	}
	if got := track.CueAt(6 * time.Second); got != "Late, yes, indeed!" {
		t.Fatalf("CueAt(6s) = %q, want %q", got, "Late, yes, indeed!")
	}
	if got := track.CueAt(11 * time.Second); got != "Lower\nbreak" {
		t.Fatalf("CueAt(11s) = %q, want %q", got, "Lower\nbreak")
	}
	if got := track.CueAt(3750 * time.Millisecond); got != "" {
		t.Fatalf("expected empty cue at end boundary, got %q", got)
	}

	// Custom column order in SSA Format line.
	ssa := "[Events]\n" +
		"Format: Marked, Start, End, Style, Text\n" +
		"Dialogue: Marked=0,0:01:02.05,0:01:04.10,Default,Hello, world\n"
	ssaTrack := ParseSubtitle("unknown.txt", ssa)
	if len(ssaTrack.Cues) != 1 {
		t.Fatalf("expected 1 sniffed SSA cue, got %d", len(ssaTrack.Cues))
	}
	if got := ssaTrack.CueAt(62050 * time.Millisecond); got != "Hello, world" {
		t.Fatalf("SSA CueAt(62.05s) = %q, want %q", got, "Hello, world")
	}

	// VTT delegation through ParseSubtitle.
	vttTrack := ParseSubtitle("sub.vtt", "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\n<b>Hi</b>\n")
	if got := vttTrack.CueAt(2 * time.Second); got != "Hi" {
		t.Fatalf("VTT CueAt(2s) = %q, want %q", got, "Hi")
	}

	// ParseSubtitleFile with temp file and oversized file guard.
	dir := t.TempDir()
	subPath := filepath.Join(dir, "test.ass")
	if err := os.WriteFile(subPath, []byte(ass), 0o644); err != nil {
		t.Fatalf("write temp ass: %v", err)
	}
	ft, err := ParseSubtitleFile(subPath)
	if err != nil {
		t.Fatalf("ParseSubtitleFile: %v", err)
	}
	if len(ft.Cues) != 3 {
		t.Fatalf("expected 3 cues from file, got %d", len(ft.Cues))
	}

	bigPath := filepath.Join(dir, "huge.srt")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatalf("create huge.srt: %v", err)
	}
	if err := f.Truncate(maxSubtitleFileBytes + 1); err != nil {
		f.Close()
		t.Fatalf("truncate huge.srt: %v", err)
	}
	f.Close()
	if _, err := ParseSubtitleFile(bigPath); err == nil {
		t.Fatal("expected error for subtitle file exceeding 20 MiB")
	}
}

func TestParseSeasonEpisode(t *testing.T) {
	cases := []struct {
		name   string
		season int
		ep     int
		ok     bool
	}{
		{"Show.S01E05.1080p.WEB-DL.mkv", 1, 5, true},
		{"show.s1e5.mkv", 1, 5, true},
		{"Show.S02.E09.mkv", 2, 9, true},
		{"Show.S03_E12.mp4", 3, 12, true},
		{"Show.S01 - E04.mkv", 1, 4, true},
		{"Show.1x04.HDTV.mkv", 1, 4, true},
		{"Show.02x11.mkv", 2, 11, true},
		{"Show Season 1 Episode 5.mkv", 1, 5, true},
		{"Show - Episode 07.mkv", 0, 7, true},
		{"Show Ep 03.mkv", 0, 3, true},
		{"Show.Ep.06.720p.mkv", 0, 6, true},
		{"Show.E08.mkv", 0, 8, true},
		{"Season 2/Episode 05.mkv", 2, 5, true},
		{"[SubsPlease] Frieren - 12 [1080p].mkv", 0, 12, true},
		{"[Group] Anime - 2024 - 04 [1080p].mkv", 0, 4, true},
		{"Anime [05] [720p].mkv", 0, 5, true},
		{"Anime - 09v2 [1080p].mkv", 0, 9, true},
		// Non-matches
		{"Movie.1920x1080.BluRay.mkv", 0, 0, false},
		{"Movie.1280x720.x264.mkv", 0, 0, false},
		{"Movie.3840x2160.x265.mkv", 0, 0, false},
		{"Movie - 2024 [1080p].mkv", 0, 0, false},
		{"Movie [264] [265].mkv", 0, 0, false},
		// Sample / extra rejections
		{"Show.S01E05.Sample.mkv", 0, 0, false},
		{"Show.S01E01.TRAILER.mp4", 0, 0, false},
		{"Featurette - Making Of S01E02.mkv", 0, 0, false},
		{"Show.S01E03.Promo.mp4", 0, 0, false},
		{"Deleted Scene 01.mkv", 0, 0, false},
		{"Extras/Show.S01E04.mkv", 0, 0, false},
		{"Show/extras/behind.mkv", 0, 0, false},
	}

	for _, tc := range cases {
		s, e, ok := ParseSeasonEpisode(tc.name)
		if ok != tc.ok || s != tc.season || e != tc.ep {
			t.Errorf("ParseSeasonEpisode(%q) = (%d, %d, %v), want (%d, %d, %v)",
				tc.name, s, e, ok, tc.season, tc.ep, tc.ok)
		}
	}
}

func TestExtractBatchEpisodes(t *testing.T) {
	files := []FileInfo{
		{Index: 0, Path: "Pack/Show.S02E02.mkv", Name: "Show.S02E02.mkv", Length: 1000, IsVideo: true},
		{Index: 1, Path: "Pack/Show.S01E03.mkv", Name: "Show.S01E03.mkv", Length: 1000, IsVideo: true},
		{Index: 2, Path: "Pack/Show.S02E01.mkv", Name: "Show.S02E01.mkv", Length: 1000, IsVideo: true},
		{Index: 3, Path: "Pack/Show.S02E01.Sample.mkv", Name: "Show.S02E01.Sample.mkv", Length: 1000, IsVideo: true},
		{Index: 4, Path: "Pack/Show.S02E99.mkv", Name: "Show.S02E99.mkv", Length: 20, IsVideo: true}, // < 5% median (1000)
		{Index: 5, Path: "Pack/Extras/Show.S02E03.mkv", Name: "Show.S02E03.mkv", Length: 1000, IsVideo: true},
		{Index: 6, Path: "Pack/readme.txt", Name: "readme.txt", Length: 1000, IsVideo: false},
	}

	// Scoped to Season 2: sample, extras, tiny clip, non-video, and S01 excluded; sorted ascending.
	s2 := ExtractBatchEpisodes(files, 2)
	if len(s2) != 2 {
		t.Fatalf("expected 2 season-2 episodes, got %d: %+v", len(s2), s2)
	}
	if s2[0].FileIndex != 2 || s2[0].Season != 2 || s2[0].Episode != 1 {
		t.Fatalf("unexpected first S2 episode: %+v", s2[0])
	}
	if s2[1].FileIndex != 0 || s2[1].Season != 2 || s2[1].Episode != 2 {
		t.Fatalf("unexpected second S2 episode: %+v", s2[1])
	}

	// Unscoped (targetSeason=0): includes S01E03 before S02E01, S02E02.
	all := ExtractBatchEpisodes(files, 0)
	if len(all) != 3 {
		t.Fatalf("expected 3 total episodes, got %d: %+v", len(all), all)
	}
	if all[0].Season != 1 || all[0].Episode != 3 || all[1].Episode != 1 || all[2].Episode != 2 {
		t.Fatalf("unexpected sort order for all seasons: %+v", all)
	}

	// Fallback when no episode numbers parse.
	unparsed := []FileInfo{
		{Index: 0, Path: "b.mkv", Name: "b.mkv", Length: 500, IsVideo: true},
		{Index: 1, Path: "a.mkv", Name: "a.mkv", Length: 500, IsVideo: true},
	}
	fb := ExtractBatchEpisodes(unparsed, 4)
	if len(fb) != 2 || fb[0].FileIndex != 1 || fb[0].Season != 4 || fb[0].Episode != 1 || fb[1].Episode != 2 {
		t.Fatalf("unexpected fallback episodes: %+v", fb)
	}

	// BatchEpisode.Complete helper.
	if (BatchEpisode{Length: 100, BytesCompleted: 99}).Complete() {
		t.Fatal("expected incomplete episode")
	}
	if !(BatchEpisode{Length: 100, BytesCompleted: 100}).Complete() {
		t.Fatal("expected complete episode")
	}
	if (BatchEpisode{Length: 0, BytesCompleted: 0}).Complete() {
		t.Fatal("expected zero-length episode to be incomplete")
	}
}

func TestSessionNextBatchEpisodeAndPrefetchSafety(t *testing.T) {
	// Nil session safety.
	var nilSess *Session
	if _, ok := nilSess.NextBatchEpisode(1, 1); ok {
		t.Fatal("expected nil session NextBatchEpisode to return false")
	}
	nilSess.PrefetchFile(0)
	nilSess.ClearPrefetch()

	// Local session with batch-like files: NextBatchEpisode works, Prefetch/Clear are no-ops.
	localSess := &Session{
		localPath:       "/tmp/fake.mp4",
		ready:           true,
		fileIndex:       0,
		prefetchedIndex: -1,
		files: []FileInfo{
			{Index: 0, Path: "Pack/Show.S01E01.mkv", Name: "Show.S01E01.mkv", Length: 1000, IsVideo: true},
			{Index: 1, Path: "Pack/Show.S01E03.mkv", Name: "Show.S01E03.mkv", Length: 1000, IsVideo: true},
			{Index: 2, Path: "Pack/Show.S01E02.mkv", Name: "Show.S01E02.mkv", Length: 1000, IsVideo: true},
		},
	}

	// Lowest episode > 1 is E02 (fileIndex 2).
	next, ok := localSess.NextBatchEpisode(1, 1)
	if !ok || next.Episode != 2 || next.FileIndex != 2 {
		t.Fatalf("expected E02 (idx 2), got (%+v, %v)", next, ok)
	}
	// Lowest episode > 2 is E03 (fileIndex 1).
	next, ok = localSess.NextBatchEpisode(1, 2)
	if !ok || next.Episode != 3 || next.FileIndex != 1 {
		t.Fatalf("expected E03 (idx 1), got (%+v, %v)", next, ok)
	}
	// No episode after E03.
	if _, ok := localSess.NextBatchEpisode(1, 3); ok {
		t.Fatal("expected no next episode after E03")
	}
	// currentEpisode <= 0 uses next file after s.fileIndex in sorted slice (E01 -> E02).
	next, ok = localSess.NextBatchEpisode(1, 0)
	if !ok || next.Episode != 2 || next.FileIndex != 2 {
		t.Fatalf("expected E02 when currentEpisode=0, got (%+v, %v)", next, ok)
	}
	// When active file is the last sorted file (E03), currentEpisode <= 0 returns false.
	localSess.fileIndex = 1
	if _, ok := localSess.NextBatchEpisode(1, 0); ok {
		t.Fatal("expected false when active file is last sorted episode")
	}

	// PrefetchFile / ClearPrefetch must be safe no-ops on local, stopped, and nil-torrent sessions.
	localSess.PrefetchFile(2)
	if localSess.prefetchedIndex != -1 {
		t.Fatalf("expected local session prefetchedIndex to remain -1, got %d", localSess.prefetchedIndex)
	}
	localSess.ClearPrefetch()

	stoppedSess := &Session{
		stopped:         true,
		ready:           true,
		fileIndex:       0,
		prefetchedIndex: 1,
	}
	stoppedSess.PrefetchFile(2)
	if stoppedSess.prefetchedIndex != 1 {
		t.Fatalf("expected stopped session PrefetchFile to be no-op, got %d", stoppedSess.prefetchedIndex)
	}
	stoppedSess.ClearPrefetch()
	if stoppedSess.prefetchedIndex != -1 {
		t.Fatalf("expected stopped session ClearPrefetch to reset prefetchedIndex to -1, got %d", stoppedSess.prefetchedIndex)
	}

	noTorrentSess := &Session{
		ready:           true,
		fileIndex:       0,
		prefetchedIndex: -1,
		files: []FileInfo{
			{Index: 0, Name: "a.mkv", Length: 100, IsVideo: true},
			{Index: 1, Name: "b.mkv", Length: 100, IsVideo: true},
		},
	}
	noTorrentSess.PrefetchFile(1)
	if noTorrentSess.prefetchedIndex != -1 {
		t.Fatalf("expected nil-torrent PrefetchFile to remain -1, got %d", noTorrentSess.prefetchedIndex)
	}
	noTorrentSess.PrefetchFile(-1)
	noTorrentSess.PrefetchFile(0)
	noTorrentSess.ClearPrefetch()

	// NextBatchEpisode returns false when candidate matches active file index.
	localSess.fileIndex = 2 // E02
	if next, ok := localSess.NextBatchEpisode(1, 1); ok {
		t.Fatalf("expected false when next episode equals active file index, got %+v", next)
	}
}

func TestSessionContiguousAheadBytesSafety(t *testing.T) {
	var nilSess *Session
	if got := nilSess.ContiguousAheadBytes(0); got != 0 {
		t.Fatalf("nil session: got %d, want 0", got)
	}

	localSess := &Session{
		localPath: "/tmp/movie.mp4",
		ready:     true,
		fileIndex: 0,
		files:     []FileInfo{{Index: 0, Name: "movie.mp4", Length: 1000, IsVideo: true}},
	}
	if got := localSess.ContiguousAheadBytes(250); got != 750 {
		t.Fatalf("local session offset 250: got %d, want 750", got)
	}
	if got := localSess.ContiguousAheadBytes(1200); got != 0 {
		t.Fatalf("local session past EOF: got %d, want 0", got)
	}

	noTorrent := &Session{ready: true, fileIndex: 0, files: []FileInfo{{Index: 0, Length: 1000}}}
	if got := noTorrent.ContiguousAheadBytes(0); got != 0 {
		t.Fatalf("nil torrent session: got %d, want 0", got)
	}
}

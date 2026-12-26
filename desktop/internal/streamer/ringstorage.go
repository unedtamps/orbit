package streamer

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	g "github.com/anacrolix/generics"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

const defaultRingBufferBytes int64 = 48 << 20 // 48 MiB

var errPieceExceedsCap = errors.New("streamer ring storage: piece size exceeds ring buffer capacity")

type pieceKey struct {
	ih    metainfo.Hash
	index int
}

type ringEntry struct {
	key      pieceKey
	data     []byte
	length   int64
	complete bool
	elem     *list.Element
}

// RingStorage is a pure in-memory, bounded LRU ring-buffer implementation of
// storage.ClientImplCloser. It writes zero bytes to disk and strictly bounds
// allocated piece buffers to capBytes.
type RingStorage struct {
	mu        sync.Mutex
	capBytes  int64
	usedBytes int64
	entries   map[pieceKey]*ringEntry
	lru       *list.List // front = most recently used, back = least recently used
	lastRead  map[metainfo.Hash]int
	pinned    map[metainfo.Hash]map[int]struct{}
	capFunc   func() (int64, bool)
}

var _ storage.ClientImplCloser = (*RingStorage)(nil)

// NewRingStorage creates an in-memory bounded ring-buffer storage with the
// given byte capacity. If capBytes <= 0, it defaults to 48 MiB.
func NewRingStorage(capBytes int64) *RingStorage {
	if capBytes <= 0 {
		capBytes = defaultRingBufferBytes
	}
	rs := &RingStorage{
		capBytes: capBytes,
		entries:  make(map[pieceKey]*ringEntry),
		lru:      list.New(),
		lastRead: make(map[metainfo.Hash]int),
		pinned:   make(map[metainfo.Hash]map[int]struct{}),
	}
	rs.capFunc = func() (int64, bool) {
		return rs.capBytes, true
	}
	return rs
}

// UsedBytes returns the total number of bytes currently held in piece buffers.
func (s *RingStorage) UsedBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usedBytes
}

// CapBytes returns the configured ring-buffer capacity in bytes.
func (s *RingStorage) CapBytes() int64 {
	return s.capBytes
}

// PinPieces marks critical piece indices (such as container headers and MP4
// moov / MKV Cues tail pieces) to be spared during normal LRU eviction.
func (s *RingStorage) PinPieces(ih metainfo.Hash, indices ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(indices) == 0 {
		delete(s.pinned, ih)
		return
	}
	set := make(map[int]struct{}, len(indices))
	for _, idx := range indices {
		set[idx] = struct{}{}
	}
	s.pinned[ih] = set
}

// Reset drops all cached piece buffers and resets used bytes to zero.
func (s *RingStorage) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.entries {
		e.data = nil
		e.elem = nil
		delete(s.entries, k)
	}
	s.lru.Init()
	clear(s.lastRead)
	clear(s.pinned)
	s.usedBytes = 0
}

// Close releases all buffered piece data.
func (s *RingStorage) Close() error {
	s.Reset()
	return nil
}

// OpenTorrent binds a torrent infohash to this shared ring storage.
func (s *RingStorage) OpenTorrent(_ context.Context, _ *metainfo.Info, infoHash metainfo.Hash) (storage.TorrentImpl, error) {
	return storage.TorrentImpl{
		Piece: func(p metainfo.Piece) storage.PieceImpl {
			return &ringPiece{
				store:  s,
				key:    pieceKey{ih: infoHash, index: p.Index()},
				length: p.Length(),
			}
		},
		PieceWithHash: func(p metainfo.Piece, _ g.Option[[]byte]) storage.PieceImpl {
			return &ringPiece{
				store:  s,
				key:    pieceKey{ih: infoHash, index: p.Index()},
				length: p.Length(),
			}
		},
		Close: func() error {
			s.dropTorrent(infoHash)
			return nil
		},
		Capacity: &s.capFunc,
	}, nil
}

func (s *RingStorage) dropTorrent(ih metainfo.Hash) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.entries {
		if k.ih == ih {
			s.removeEntryLocked(e)
		}
	}
	delete(s.lastRead, ih)
	delete(s.pinned, ih)
}

func (s *RingStorage) removeEntryLocked(e *ringEntry) {
	if e.elem != nil {
		s.lru.Remove(e.elem)
		e.elem = nil
	}
	s.usedBytes -= int64(len(e.data))
	e.data = nil
	e.complete = false
	delete(s.entries, e.key)
}

// evictForLocked frees enough space so that usedBytes+needed <= capBytes.
// It prefers to evict least-recently-used pieces that are neither excluded nor
// the most-recently-read piece for their torrent, falling back to pinned
// pieces only if strictly necessary to stay within capBytes.
func (s *RingStorage) evictForLocked(needed int64, exclude pieceKey) {
	if s.usedBytes+needed <= s.capBytes {
		return
	}
	// Pass 1: spare exclude, each torrent's most-recently-read piece, and pinned
	// container header/tail pieces.
	for elem := s.lru.Back(); elem != nil && s.usedBytes+needed > s.capBytes; {
		prev := elem.Prev()
		e := elem.Value.(*ringEntry)
		pinnedIdx, hasPinned := s.lastRead[e.key.ih]
		isPinned := hasPinned && pinnedIdx == e.key.index
		if !isPinned {
			if pset := s.pinned[e.key.ih]; pset != nil {
				_, isPinned = pset[e.key.index]
			}
		}
		if e.key != exclude && !isPinned {
			s.removeEntryLocked(e)
		}
		elem = prev
	}
	// Pass 2: if still over cap, evict pinned pieces too (still sparing exclude).
	for elem := s.lru.Back(); elem != nil && s.usedBytes+needed > s.capBytes; {
		prev := elem.Prev()
		e := elem.Value.(*ringEntry)
		if e.key != exclude {
			s.removeEntryLocked(e)
		}
		elem = prev
	}
}

type ringPiece struct {
	store  *RingStorage
	key    pieceKey
	length int64
}

var _ storage.PieceImpl = (*ringPiece)(nil)

func (p *ringPiece) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative read offset: %d", off)
	}
	if len(b) == 0 {
		return 0, nil
	}

	s := p.store
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[p.key]
	if !ok || e.data == nil {
		// Returning io.EOF signals storage.Piece.ReadAt to mark this piece
		// incomplete so anacrolix/torrent can re-fetch it from peers.
		return 0, io.EOF
	}
	if off >= int64(len(e.data)) {
		return 0, io.EOF
	}

	s.lru.MoveToFront(e.elem)
	s.lastRead[p.key.ih] = p.key.index

	n := copy(b, e.data[off:])
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func (p *ringPiece) WriteAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative write offset: %d", off)
	}
	end := off + int64(len(b))
	if end < off {
		return 0, fmt.Errorf("write offset overflow")
	}

	s := p.store
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[p.key]
	if !ok {
		allocLen := p.length
		if allocLen < end {
			allocLen = end
		}
		if allocLen > s.capBytes {
			return 0, errPieceExceedsCap
		}
		s.evictForLocked(allocLen, p.key)
		if s.usedBytes+allocLen > s.capBytes {
			return 0, errPieceExceedsCap
		}
		e = &ringEntry{
			key:    p.key,
			data:   make([]byte, allocLen),
			length: allocLen,
		}
		e.elem = s.lru.PushFront(e)
		s.entries[p.key] = e
		s.usedBytes += allocLen
	} else {
		if end > int64(len(e.data)) {
			delta := end - int64(len(e.data))
			if s.usedBytes+delta > s.capBytes {
				s.evictForLocked(delta, p.key)
			}
			if s.usedBytes+delta > s.capBytes {
				return 0, errPieceExceedsCap
			}
			grown := make([]byte, end)
			copy(grown, e.data)
			e.data = grown
			e.length = end
			s.usedBytes += delta
		}
		s.lru.MoveToFront(e.elem)
	}

	n := copy(e.data[off:], b)
	return n, nil
}

func (p *ringPiece) MarkComplete() error {
	s := p.store
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[p.key]
	if !ok {
		return nil
	}
	e.complete = true
	s.lru.MoveToFront(e.elem)
	return nil
}

func (p *ringPiece) MarkNotComplete() error {
	s := p.store
	s.mu.Lock()
	defer s.mu.Unlock()

	if e, ok := s.entries[p.key]; ok {
		s.removeEntryLocked(e)
	}
	return nil
}

func (p *ringPiece) Completion() storage.Completion {
	s := p.store
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[p.key]
	if !ok || !e.complete {
		return storage.Completion{Complete: false, Ok: true}
	}
	return storage.Completion{Complete: true, Ok: true}
}

package debezium

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/deedglass/deedglass/internal/witness/feed"
)

type streamState struct {
	opts        Options
	feed        *Feed
	byID        map[string]*builder
	order       []string
	openEvents  int
	maxOpenTx   int
	maxTxEvents int
}

func newStreamState(opts Options, maxOpenTx, maxTxEvents int) *streamState {
	return &streamState{
		opts:        opts,
		feed:        &Feed{},
		byID:        map[string]*builder{},
		maxOpenTx:   maxOpenTx,
		maxTxEvents: maxTxEvents,
	}
}

func (s *streamState) getOrCreate(id string) (*builder, error) {
	if b, ok := s.byID[id]; ok {
		return b, nil
	}
	if s.maxOpenTx > 0 && len(s.byID) >= s.maxOpenTx {
		return nil, feed.ErrTxLimitExceeded
	}
	b := &builder{id: id, seen: map[int][]byte{}, keyCols: map[string][]string{}}
	s.byID[id] = b
	s.order = append(s.order, id)
	return b, nil
}

func (s *streamState) evict(id string, evCount int) {
	delete(s.byID, id)
	s.openEvents -= evCount
	if s.openEvents < 0 {
		s.openEvents = 0
	}
}

func (s *streamState) addEvent(line int, ev *event, popReady bool) (feed.Tx, bool, error) {
	switch {
	case ev.Status == "BEGIN" || ev.Status == "END":
		b, err := s.getOrCreate(ev.ID)
		if err != nil {
			return feed.Tx{}, false, err
		}
		if ev.Status == "BEGIN" {
			b.begin = true
		} else {
			b.end = ev
		}
		if popReady && isReadyToEmit(b) {
			return s.emitBuilder(ev.ID, b)
		}
		return feed.Tx{}, false, nil
	case ev.DDL != nil, ev.Source == nil, ev.Op == "", ev.Op == "m":
		s.feed.Skipped++
		return feed.Tx{}, false, nil
	case ev.Op == "r" || snapshotting(ev.Source.Snapshot):
		s.feed.Skipped++
		return feed.Tx{}, false, nil
	}
	if s.feed.Source.Method == "" {
		s.feed.Source = sourceOf(ev.Source.Connector)
	}
	id, ordered := txID(ev)
	if id == "" {
		id = "event:" + strconv.Itoa(line)
	}
	b, err := s.getOrCreate(id)
	if err != nil {
		return feed.Tx{}, false, err
	}
	if len(ev.key) > 0 {
		b.keyCols[tableOf(ev.Source)] = sortedKeys(ev.key)
	}
	if !ordered {
		b.noOrder = true
	} else {
		n := ev.Transaction.TotalOrder
		if prev, dup := b.seen[n]; dup {
			if !bytes.Equal(canonJSON(prev), canonJSON(ev.raw)) {
				return feed.Tx{}, false, fmt.Errorf("line %d: transaction %s has two different events at position %d", line, id, n)
			}
			return feed.Tx{}, false, nil
		}
		b.seen[n] = ev.raw
	}
	if s.maxTxEvents > 0 && s.openEvents >= s.maxTxEvents {
		return feed.Tx{}, false, feed.ErrTxLimitExceeded
	}
	b.events = append(b.events, ev)
	s.openEvents++
	s.feed.Events++
	if popReady && isReadyToEmit(b) {
		return s.emitBuilder(id, b)
	}
	return feed.Tx{}, false, nil
}

func isReadyToEmit(b *builder) bool {
	if !b.begin || b.end == nil {
		return false
	}
	if b.end.EventCount == nil {
		return true
	}
	n := *b.end.EventCount
	if b.noOrder {
		return len(b.events) >= n
	}
	return len(b.seen) >= n
}

func (s *streamState) emitBuilder(id string, b *builder) (feed.Tx, bool, error) {
	evCount := len(b.events)
	s.evict(id, evCount)
	if evCount == 0 {
		return feed.Tx{}, false, nil
	}
	tx, err := build(b, s.opts, s.feed.Source)
	if err != nil {
		return feed.Tx{}, false, err
	}
	return tx, true, nil
}

func (s *streamState) flushAll() ([]feed.Tx, error) {
	var out []feed.Tx
	for _, id := range s.order {
		b, ok := s.byID[id]
		if !ok {
			continue
		}
		delete(s.byID, id)
		if len(b.events) == 0 {
			continue
		}
		tx, err := build(b, s.opts, s.feed.Source)
		if err != nil {
			return nil, err
		}
		out = append(out, tx)
	}
	s.openEvents = 0
	return out, nil
}

// StreamRead incrementally consumes NDJSON Debezium events from r with bounded memory (MaxOpenTx,
// MaxTxEvents, MaxLineBytes). Completed transactions emit immediately upon COMMIT/END without
// loading the whole stream to EOF; dangling unclosed transactions flush at EOF as feed_incomplete.
func StreamRead(ctx context.Context, r io.Reader, o Options, sopts feed.StreamOptions, emit func(feed.Source, feed.Tx) error) error {
	sopts = sopts.WithDefaults()
	st := newStreamState(o, sopts.MaxOpenTx, sopts.MaxTxEvents)
	err := feed.ConsumeStream(ctx, r, sopts, func(lineNo int, line []byte) ([]feed.Tx, error) {
		evs, err := parseLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		var ready []feed.Tx
		for _, ev := range evs {
			tx, ok, err := st.addEvent(lineNo, ev, true)
			if err != nil {
				return nil, err
			}
			if ok {
				ready = append(ready, tx)
			}
		}
		return ready, nil
	}, func(tx feed.Tx) error {
		src := st.feed.Source
		if src.Method == "" {
			src = feed.Source{Via: "Debezium", Database: "the database", Method: "debezium"}
		}
		return emit(src, tx)
	})
	if err != nil {
		return err
	}
	dangling, err := st.flushAll()
	if err != nil {
		return err
	}
	src := st.feed.Source
	if src.Method == "" {
		src = feed.Source{Via: "Debezium", Database: "the database", Method: "debezium"}
	}
	for _, tx := range dangling {
		if err := emit(src, tx); err != nil {
			return err
		}
	}
	return nil
}

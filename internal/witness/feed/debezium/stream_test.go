package debezium

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/witness"
	"github.com/deedglass/deedglass/internal/witness/feed"
	"github.com/deedglass/deedglass/internal/witness/l2"
)

func txEvents(txID string, orderID int) []string {
	return []string{
		fmt.Sprintf(`{"status":"BEGIN","id":%q}`, txID),
		fmt.Sprintf(`{"before":{"id":%d,"status":"open"},"after":{"id":%d,"status":"shipped"},"source":{"connector":"mysql","db":"shop","table":"orders","ts_ms":1000,"file":"bin.1","pos":100,"row":0,"gtid":%q},"op":"u","transaction":{"id":%q,"total_order":1,"data_collection_order":1}}`, orderID, orderID, txID, txID),
		fmt.Sprintf(`{"status":"END","id":%q,"event_count":1,"data_collections":[{"data_collection":"shop.orders","event_count":1}]}`, txID),
	}
}

func TestStreamReadIncrementalAndMemoryBound(t *testing.T) {
	// Pipe emits tx-1 BEFORE tx-2 is written: Verify emit callback fires immediately on tx-1 END
	// without waiting for EOF.
	pr, pw := io.Pipe()
	emitted := make(chan feed.Tx, 8)
	done := make(chan error, 1)

	go func() {
		done <- StreamRead(context.Background(), pr, Options{PK: map[string][]string{"shop.orders": {"id"}}},
			feed.StreamOptions{MaxOpenTx: 2, MaxTxEvents: 100, MaxLineBytes: 1 << 20},
			func(_ feed.Source, tx feed.Tx) error {
				emitted <- tx
				return nil
			})
	}()

	for _, l := range txEvents("tx-1", 1) {
		_, _ = io.WriteString(pw, l+"\n")
	}
	tx1 := <-emitted
	if tx1.ID != "tx-1" || tx1.Incomplete != "" || tx1.Counts["shop.orders"].Update != 1 {
		t.Fatalf("unexpected incremental tx-1: %+v", tx1)
	}

	// Stream 20 more sequential transactions with MaxOpenTx=2 to verify completed txs are evicted.
	for i := 2; i <= 21; i++ {
		for _, l := range txEvents(fmt.Sprintf("tx-%d", i), i) {
			_, _ = io.WriteString(pw, l+"\n")
		}
		got := <-emitted
		if got.ID != fmt.Sprintf("tx-%d", i) || got.Incomplete != "" {
			t.Fatalf("unexpected tx-%d: %+v", i, got)
		}
	}
	_ = pw.Close()
	if err := <-done; err != nil {
		t.Fatalf("StreamRead failed: %v", err)
	}
}

func TestStreamReadOpenTxCapAndIncompleteEOF(t *testing.T) {
	// Opening 3 concurrent transactions with MaxOpenTx=2 fails closed with ErrTxLimitExceeded.
	var concurrent bytes.Buffer
	for _, id := range []string{"open-1", "open-2", "open-3"} {
		fmt.Fprintf(&concurrent, `{"status":"BEGIN","id":%q}`+"\n", id)
	}
	err := StreamRead(context.Background(), &concurrent, Options{},
		feed.StreamOptions{MaxOpenTx: 2, MaxTxEvents: 100},
		func(feed.Source, feed.Tx) error { return nil })
	if !errors.Is(err, feed.ErrTxLimitExceeded) {
		t.Fatalf("expected ErrTxLimitExceeded on MaxOpenTx cap, got %v", err)
	}

	// Dangling unclosed BEGIN at EOF must flush as incomplete (feed_incomplete -> UNVERIFIABLE).
	dangling := strings.Join([]string{
		`{"status":"BEGIN","id":"dangling-1"}`,
		`{"after":{"id":7,"status":"open"},"source":{"connector":"mysql","db":"shop","table":"orders","ts_ms":1000,"file":"bin.1","pos":10,"row":0,"gtid":"dangling-1"},"op":"c","transaction":{"id":"dangling-1","total_order":1,"data_collection_order":1}}`,
	}, "\n")
	var txs []feed.Tx
	var lastSrc feed.Source
	err = StreamRead(context.Background(), strings.NewReader(dangling), Options{PK: map[string][]string{"shop.orders": {"id"}}},
		feed.StreamOptions{}, func(src feed.Source, tx feed.Tx) error {
			lastSrc = src
			txs = append(txs, tx)
			return nil
		})
	if err != nil {
		t.Fatalf("dangling EOF StreamRead error: %v", err)
	}
	if len(txs) != 1 || txs[0].Incomplete == "" {
		t.Fatalf("expected 1 incomplete tx, got %+v", txs)
	}
	out, err := feed.EvaluateTx(feed.Input{
		Source: lastSrc,
		Derive: l2.DeriveInput{Tool: l2.ToolExecute, SQL: "INSERT INTO shop.orders (id, status) VALUES (7, 'open')"},
	}, txs[0])
	if err != nil {
		t.Fatalf("EvaluateTx: %v", err)
	}
	if out.Outcome.Decision.Verdict != witness.Unverifiable || out.Outcome.Decision.Reasons[0].Code != witness.CodeFeedIncomplete {
		t.Fatalf("expected UNVERIFIABLE/feed_incomplete, got %+v", out.Outcome.Decision)
	}
}

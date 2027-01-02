package feed

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/deedglass/deedglass/internal/witness"
	"github.com/deedglass/deedglass/internal/witness/l2"
)

// Streaming bounds matching S16 §2.
const (
	DefaultMaxOpenTx    = 1024
	DefaultMaxTxEvents  = 50_000
	DefaultMaxLineBytes = 4 << 20
)

// ErrTxLimitExceeded is returned fail-closed when an incremental stream exceeds MaxOpenTx or
// MaxTxEvents in flight before committing.
var ErrTxLimitExceeded = errors.New("feed: tx_limit_exceeded: streaming transaction buffer limit exceeded")

// StreamOptions bounds memory of ConsumeStream and Debezium StreamRead.
type StreamOptions struct {
	MaxOpenTx    int
	MaxTxEvents  int
	MaxLineBytes int
}

// WithDefaults fills unset limits cleanly.
func (o StreamOptions) WithDefaults() StreamOptions {
	if o.MaxOpenTx <= 0 {
		o.MaxOpenTx = DefaultMaxOpenTx
	}
	if o.MaxTxEvents <= 0 {
		o.MaxTxEvents = DefaultMaxTxEvents
	}
	if o.MaxLineBytes <= 0 {
		o.MaxLineBytes = DefaultMaxLineBytes
	}
	return o
}

// TxOutcome carries the Witness verdict for a single streamed transaction.
type TxOutcome struct {
	Tx          Tx
	Attribution string
	Outcome     witness.Outcome
	Result      l2.Result
}

// EvaluateTx evaluates one completed (or incomplete dangling) transaction incrementally.
func EvaluateTx(in Input, tx Tx) (TxOutcome, error) {
	single := in
	single.Txs = []Tx{tx}
	rep, err := Evaluate(single)
	if err != nil {
		return TxOutcome{}, err
	}
	return TxOutcome{
		Tx:          tx,
		Attribution: rep.Attribution,
		Outcome:     rep.Outcome,
		Result:      rep.Result,
	}, nil
}

// ConsumeStream reads NDJSON lines incrementally with bounded scanner buffers, pushing each trimmed
// line into push and emitting ready transactions immediately without waiting for EOF.
func ConsumeStream(ctx context.Context, r io.Reader, opts StreamOptions, push func(lineNo int, raw []byte) ([]Tx, error), emit func(Tx) error) error {
	opts = opts.WithDefaults()
	sc := bufio.NewScanner(r)
	initBuf := min(64<<10, opts.MaxLineBytes)
	sc.Buffer(make([]byte, initBuf), opts.MaxLineBytes)
	lineNo := 0
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		ready, err := push(lineNo, line)
		if err != nil {
			return err
		}
		for _, tx := range ready {
			if err := emit(tx); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("line %d is longer than %d bytes", lineNo+1, opts.MaxLineBytes)
		}
		return err
	}
	return nil
}

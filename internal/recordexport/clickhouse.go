// Package recordexport formats zero-PHI deed records for external analytical sinks such as ClickHouse.
package recordexport

import (
	"bytes"
	"encoding/json"
	"io"
	"time"
)

// ClickHouseRow is a flat, zero-PHI schema designed for ClickHouse JSONEachRow ingestion.
type ClickHouseRow struct {
	DeedID    string    `json:"deed_id"`
	Seq       uint64    `json:"seq"`
	IssuedAt  time.Time `json:"issued_at"`
	Org       string    `json:"org"`
	Agent     string    `json:"agent"`
	Connector string    `json:"connector"`
	Tool      string    `json:"tool"`
	Decision  string    `json:"decision"`
	Verdict   string    `json:"verdict"`
	BodyHash  string    `json:"body_hash"`
	SealKeyID string    `json:"seal_key_id"`
}

// WriteClickHouseJSONEachRow encodes rows as newline-delimited JSON objects (ClickHouse JSONEachRow format).
func WriteClickHouseJSONEachRow(w io.Writer, rows []ClickHouseRow) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		buf.Reset()
		if err := enc.Encode(r); err != nil {
			return err
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

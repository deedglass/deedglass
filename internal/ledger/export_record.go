package ledger

import (
	"context"
	"io"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/buildinfo"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/recordexport"
)

// IsRecordFormat reports whether format is one of the recordexport streaming formats supported on
// GET /v1/deeds/export (otel-genai, ocsf, prov-json, fhir, cef, splunk-hec, csv).
func IsRecordFormat(format string) bool {
	return slices.Contains(recordexport.Formats, format)
}

// ExportRecordFormat streams org's deeds in r through internal/recordexport in format from one
// REPEATABLE READ READ ONLY snapshot in seq order. When w implements ExportStarter, headers are set
// after the first row is read and before any exported bytes are written; an empty range returns
// EmptyRangeError without calling ExportStarting or Close.
func (l *Ledger) ExportRecordFormat(ctx context.Context, org ids.OrgID, r Range, format string, w io.Writer) (recordexport.Stats, error) {
	if !IsRecordFormat(format) {
		return recordexport.Stats{}, paramErr("format", "format must be tar.gz, fhir-auditevent, fhir-provenance, otel-genai, ocsf, prov-json, fhir, cef, splunk-hec or csv.")
	}
	rw, err := recordexport.NewWriter(w, format, recordexport.Options{
		Producer: buildinfo.Version,
		Gateway:  l.issuer,
	})
	if err != nil {
		return recordexport.Stats{}, paramErr("format", "%s", err.Error())
	}
	var count int64
	err = l.db.OrgSnapshotTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_catalog.set_config('statement_timeout', '600s', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT envelope
		    FROM deedglass.deeds
		    WHERE org_id = $1 AND ($2::bigint = 0 OR seq >= $2) AND ($3::bigint = 0 OR seq <= $3)
		      AND ($4::timestamptz IS NULL OR issued_at >= $4) AND ($5::timestamptz IS NULL OR issued_at < $5)
		    ORDER BY seq LIMIT $6`, org, r.FromSeq, r.ToSeq, r.IssuedGTE, r.IssuedLT, MaxExportDeeds+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var env []byte
			if err := rows.Scan(&env); err != nil {
				return err
			}
			if count == MaxExportDeeds {
				return paramErr("to_seq", "Export at most 1,000,000 deeds at a time. Narrow from_seq and to_seq.")
			}
			if count == 0 {
				if s, ok := w.(ExportStarter); ok {
					s.ExportStarting(org.String(), 0, 0, 0)
				}
			}
			count++
			if err := rw.Write(env); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if count == 0 {
			var head int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(pg_catalog.max(seq), 0) FROM deedglass.deeds WHERE org_id = $1`, org).Scan(&head); err != nil {
				return err
			}
			return &EmptyRangeError{From: r.FromSeq, To: r.ToSeq, Head: head}
		}
		return rw.Close()
	})
	return rw.Stats(), err
}

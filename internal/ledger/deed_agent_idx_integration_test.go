//go:build integration

package ledger_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/ledger/fake"
	"github.com/deedglass/deedglass/internal/store"
)

func TestDeedAgentIndexUsedByExplainAndListDeeds(t *testing.T) {
	ctx := context.Background()
	en := newEnv(t)
	// Seed majority traffic for agents[1..2] and sparse deeds for agA so Postgres statistics mirror
	// real multi-agent cardinality instead of empty-table estimates.
	agA := en.agents[0]
	en.run(t, en.org, []store.Agent{agA}, 1, 5, fake.Allow)
	en.run(t, en.org, en.agents[1:], 2, 300, fake.Allow)
	if _, err := en.e.Admin(t).Exec(ctx, `ANALYZE deedglass.deeds`); err != nil {
		t.Fatal(err)
	}

	// Verify ListDeeds returns deeds strictly matching agA.ID.
	list, err := en.led.ListDeeds(ctx, en.org, ledger.DeedFilter{OwnAgent: agA.ID.String(), Desc: true}, ledger.Page{Limit: 100})
	if err != nil || len(list.Data) != 5 {
		t.Fatalf("ListDeeds(OwnAgent=%s): len=%d err=%v", agA.ID, len(list.Data), err)
	}
	for i, raw := range list.Data {
		var env struct {
			Body struct {
				Agent struct {
					ID string `json:"id"`
				} `json:"agent"`
			} `json:"body"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		if env.Body.Agent.ID != agA.ID.String() {
			t.Fatalf("deed[%d] belonged to %q, want %q", i, env.Body.Agent.ID, agA.ID)
		}
	}

	// Verify Postgres query planner uses deeds_org_agent_seq_idx.
	var planJSON string
	if err := en.e.DB.OrgReadTx(ctx, en.org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `EXPLAIN (FORMAT JSON) SELECT seq, id, envelope FROM deedglass.deeds
		    WHERE org_id = $1 AND kind IN ('action', 'amendment') AND agent_id = $2
		    ORDER BY seq DESC LIMIT 20`, en.org, agA.ID.String()).Scan(&planJSON)
	}); err != nil {
		t.Fatal(err)
	}
	var parsed any
	if err := json.Unmarshal([]byte(planJSON), &parsed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(planJSON, "deeds_org_agent_seq_idx") {
		t.Fatalf("EXPLAIN plan did not use deeds_org_agent_seq_idx:\n%s", planJSON)
	}
	t.Logf("EXPLAIN verified index deeds_org_agent_seq_idx (matched %d deeds for %s)", len(list.Data), agA.ID)
}

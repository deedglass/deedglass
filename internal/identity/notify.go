package identity

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/store"
)

// identityMsg is a deedglass_identity payload (S08 §3.6), at most 200 bytes:
//
//	{"v":1,"t":"agent","org":"org_…","id":"agt_…","s":"stopped"}
//	{"v":1,"t":"key","org":"org_…","id":"key_…","p":"jJbEEMWk","s":"revoked"}
//	{"v":1,"t":"org","org":"org_…","id":"org_…","s":"stopped"}
//	{"v":1,"t":"ping","from":"<instance>","n":42}
//
// It never carries a secret, a name or a reason. "p" is a key's public prefix, the cache's key.
type identityMsg struct {
	V    int    `json:"v"`
	T    string `json:"t"` // agent | key | org | member | ping
	Org  string `json:"org,omitempty"`
	ID   string `json:"id,omitempty"`
	P    string `json:"p,omitempty"`
	S    string `json:"s,omitempty"`
	From string `json:"from,omitempty"`
	N    uint64 `json:"n,omitempty"`
}

func (m identityMsg) encode() (string, error) {
	m.V = 1
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	if len(b) > store.MaxNotifyPayload {
		return "", errors.New("identity: notification payload over 200 bytes")
	}
	return string(b), nil
}

func decodeIdentityMsg(payload string) (identityMsg, bool) {
	var m identityMsg
	if len(payload) > store.MaxNotifyPayload || json.Unmarshal([]byte(payload), &m) != nil || m.V != 1 || m.T == "" {
		return identityMsg{}, false
	}
	return m, true
}

type notifySinkKey struct{}

// orgTxNotify runs fn in an org transaction and, once committed, applies any recorded identity
// messages to the local KeyAuth cache immediately without waiting for async NOTIFY delivery.
func (s *Service) orgTxNotify(ctx context.Context, org ids.OrgID, fn func(context.Context, pgx.Tx) error) error {
	var pending []identityMsg
	txCtx := context.WithValue(ctx, notifySinkKey{}, &pending)
	if err := s.db.OrgTx(txCtx, org, fn); err != nil {
		return err
	}
	if s.keys != nil {
		for _, m := range pending {
			s.keys.applyIdentityMsg(m)
		}
	}
	return nil
}

// notify sends m on deedglass_identity inside tx: delivered only if tx commits, and a failure
// rolls the whole change back.
func (s *Service) notify(ctx context.Context, tx pgx.Tx, m identityMsg) error {
	if s.failNotify != nil {
		if err := s.failNotify(); err != nil {
			return err
		}
	}
	p, err := m.encode()
	if err != nil {
		return err
	}
	if err := s.db.NotifyIdentity(ctx, tx, p); err != nil {
		return err
	}
	if pending, ok := ctx.Value(notifySinkKey{}).(*[]identityMsg); ok {
		*pending = append(*pending, m)
	}
	return nil
}

func (k *KeyAuth) applyIdentityMsg(m identityMsg) {
	switch m.T {
	case "agent":
		k.cache.InvalidateAgent(parseAgent(m.ID))
		k.watch.recheck(m.Org, m.ID)
	case "key":
		k.cache.InvalidateKey(m.P)
	case "scim_token":
		k.cache.InvalidateSCIM(m.P)
	case "org":
		k.cache.InvalidateOrg(parseOrg(m.Org))
		k.watch.recheck(m.Org, "")
	case "member":
		k.cache.Bump()
	default:
		k.cache.Flush()
	}
}

func parseAgent(s string) ids.AgentID {
	id, _ := ids.Parse[ids.AgentKind](s)
	return id
}

func parseOrg(s string) ids.OrgID {
	id, _ := ids.Parse[ids.OrgKind](s)
	return id
}

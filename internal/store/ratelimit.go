package store

import (
	"context"
	"errors"
	"time"
)

// RateLimitChannel is the LISTEN/NOTIFY channel used to propagate rate-limit blocks across replicas (S13).
const RateLimitChannel = "deedglass_ratelimit"

// RateLimitTake atomically evaluates or consumes a distributed token-bucket unit via Postgres.
func (db *DB) RateLimitTake(ctx context.Context, key string, burst int, window time.Duration, spend bool, now time.Time) (bool, time.Duration, error) {
	if db == nil || db.pool == nil {
		return false, 0, errors.New("store: no database pool")
	}
	var allowed bool
	var waitMS int64
	err := db.pool.QueryRow(ctx, `SELECT allowed, wait_ms FROM deedglass.ratelimit_take($1, $2, $3, $4, $5)`,
		key, burst, window.Milliseconds(), spend, now.UTC()).Scan(&allowed, &waitMS)
	if err != nil {
		return false, 0, err
	}
	return allowed, time.Duration(waitMS) * time.Millisecond, nil
}

// RateLimitFailCheck checks whether key is currently locked out in Postgres.
func (db *DB) RateLimitFailCheck(ctx context.Context, key string, now time.Time) (bool, time.Duration, error) {
	if db == nil || db.pool == nil {
		return false, 0, errors.New("store: no database pool")
	}
	var allowed bool
	var waitMS int64
	err := db.pool.QueryRow(ctx, `SELECT allowed, wait_ms FROM deedglass.ratelimit_fail_check($1, $2)`,
		key, now.UTC()).Scan(&allowed, &waitMS)
	if err != nil {
		return false, 0, err
	}
	return allowed, time.Duration(waitMS) * time.Millisecond, nil
}

// RateLimitFailRecord atomically increments failures and arms/doubles penalty lockouts across replicas.
func (db *DB) RateLimitFailRecord(ctx context.Context, key string, limit int, window, cleanReset, maxPenalty time.Duration, now time.Time) (bool, time.Duration, error) {
	if db == nil || db.pool == nil {
		return false, 0, errors.New("store: no database pool")
	}
	var alreadyBlocked bool
	var waitMS int64
	maxPenSecs := max(1, int(maxPenalty.Seconds()))
	err := db.pool.QueryRow(ctx, `SELECT already_blocked, wait_ms FROM deedglass.ratelimit_fail_record($1, $2, $3, $4, $5, $6)`,
		key, limit, window.Milliseconds(), cleanReset.Milliseconds(), maxPenSecs, now.UTC()).Scan(&alreadyBlocked, &waitMS)
	if err != nil {
		return false, 0, err
	}
	return alreadyBlocked, time.Duration(waitMS) * time.Millisecond, nil
}

// PruneRateLimits deletes expired, unlocked rate-limit buckets across replicas.
func (p PreAuth) PruneRateLimits(ctx context.Context, limit int) (int64, error) {
	if limit <= 0 {
		return 0, errors.New("store: prune limit must be positive")
	}
	var n int64
	err := p.db.pool.QueryRow(ctx, `SELECT deedglass.maint_prune_rate_limits($1)`, limit).Scan(&n)
	return n, err
}

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Client is an agent allowed to call the v1 API; Scopes lists the v1 methods it may call.
type Client struct {
	ID     string
	Scopes []string
}

// newToken returns a bearer token and its SHA-256, which is all the database keeps. A fast hash is enough because
// the token has 256 random bits; there is nothing to guess.
func newToken(prefix string) (string, []byte) {
	b := make([]byte, 32)
	rand.Read(b) // never fails: crypto/rand aborts the program instead
	token := prefix + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	return token, sum[:]
}

// CreateClient issues a bearer token that works for ttl. The token is shown once. The audit log names actor.
func CreateClient(ctx context.Context, db *pgxpool.Pool, actor, id string, scopes []string, ttl time.Duration) (string, error) {
	token, sum := newToken("sg_")
	tx, err := db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO api_clients (id, token_sha256, scopes, expires_at) VALUES ($1, $2, $3, $4)`,
		id, sum, scopes, time.Now().Add(ttl))
	if isUniqueViolation(err) {
		return "", ErrConflict
	}
	if err != nil {
		return "", err
	}
	if err := audit(ctx, tx, actor, "client.token_issued", "client:"+id, map[string]any{"scopes": scopes, "ttl": ttl.String()}); err != nil {
		return "", err
	}
	return token, tx.Commit(ctx)
}

// DeleteClient revokes a client's token at once. The audit log names actor.
func DeleteClient(ctx context.Context, db *pgxpool.Pool, actor, id string) error {
	return revoke(ctx, db, `DELETE FROM api_clients WHERE id = $1`, id, actor, "client")
}

func revoke(ctx context.Context, db *pgxpool.Pool, stmt, id, actor, kind string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, stmt, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := audit(ctx, tx, actor, kind+".revoked", kind+":"+id, map[string]any{}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func ClientForToken(ctx context.Context, db *pgxpool.Pool, token string) (Client, error) {
	sum := sha256.Sum256([]byte(token))
	var c Client
	err := db.QueryRow(ctx, `SELECT id, scopes FROM api_clients WHERE token_sha256 = $1 AND expires_at > now()`, sum[:]).Scan(&c.ID, &c.Scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

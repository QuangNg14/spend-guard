package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Client is an agent allowed to call the v1 API; Scopes lists the v1 methods it may call.
type Client struct {
	ID     string
	Scopes []string
}

// CreateClient issues a new bearer token. Only its SHA-256 is stored, so the token is shown once.
func CreateClient(ctx context.Context, db *pgxpool.Pool, id string, scopes []string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := "sg_" + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	_, err := db.Exec(ctx, `INSERT INTO api_clients (id, token_sha256, scopes) VALUES ($1, $2, $3)`, id, sum[:], scopes)
	if isUniqueViolation(err) {
		return "", ErrConflict
	}
	return token, err
}

func ClientForToken(ctx context.Context, db *pgxpool.Pool, token string) (Client, error) {
	sum := sha256.Sum256([]byte(token))
	var c Client
	err := db.QueryRow(ctx, `SELECT id, scopes FROM api_clients WHERE token_sha256 = $1`, sum[:]).Scan(&c.ID, &c.Scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

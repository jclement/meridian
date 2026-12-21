// Package auth manages persisted API key metadata and group access policy.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var Groups = []string{"tiles", "routing", "elevation", "geocode"}

const defaultKeyRate = 600

type KeyInput struct {
	Name      string   `json:"name"`
	Note      string   `json:"note"`
	Groups    []string `json:"groups"`
	Origins   []string `json:"origins"`
	RateLimit int      `json:"rate_limit"`
	Enabled   *bool    `json:"enabled,omitempty"`
	Expires   *int64   `json:"expires,omitempty"`
}

type Key struct {
	ID     int64  `json:"id"`
	Prefix string `json:"prefix"`
	KeyInput
	Created  int64  `json:"created"`
	LastUsed *int64 `json:"last_used"`
}

type Policy struct {
	Groups     map[string]string `json:"groups"`
	PublicRate int               `json:"public_rate_limit"`
	Origins    []string          `json:"cors_origins"`
}

type Store struct {
	DB     *sql.DB
	Reader *sql.DB
}

func (s Store) readDB() *sql.DB {
	if s.Reader != nil {
		return s.Reader
	}
	return s.DB
}

type Invalid string

func (e Invalid) Error() string { return string(e) }

func validateKey(input *KeyInput) error {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 200 || len(input.Note) > 4000 {
		return Invalid("Enter a key name up to 200 bytes and a note up to 4000 bytes.")
	}
	if len(input.Groups) == 0 {
		return Invalid("Choose at least one endpoint group.")
	}
	for _, group := range input.Groups {
		if !validGroup(group) {
			return Invalid("Unknown endpoint group: " + group)
		}
	}
	if input.RateLimit == 0 {
		input.RateLimit = defaultKeyRate
	}
	if !validRate(input.RateLimit) {
		return Invalid("Rate limit must be between 1 and 1000000 requests per minute.")
	}
	if input.Enabled == nil {
		enabled := true
		input.Enabled = &enabled
	}
	return validateOrigins(input.Origins)
}

func validGroup(group string) bool {
	for _, allowed := range Groups {
		if group == allowed {
			return true
		}
	}
	return false
}

func validRate(rate int) bool { return rate > 0 && rate <= 1_000_000 }

func validateOrigins(origins []string) error {
	for _, origin := range origins {
		if strings.HasPrefix(origin, "*.") {
			host := strings.TrimPrefix(origin, "*.")
			parsed, err := url.Parse("https://" + host)
			if err == nil && parsed.Hostname() == host && strings.Contains(host, ".") && !strings.ContainsAny(host, "* ") {
				continue
			}
		} else if parsed := originOf(origin); parsed != "" && strings.EqualFold(parsed, origin) {
			continue
		}
		return Invalid("Enter an HTTP(S) origin or a wildcard hostname such as *.example.com.")
	}
	return nil
}

const keyColumns = "id,prefix,name,note,groups_json,origins_json,rate_limit,enabled,created,last_used,expires"

func scanKey(row interface{ Scan(...any) error }) (Key, error) {
	var key Key
	var groups, origins string
	if err := row.Scan(&key.ID, &key.Prefix, &key.Name, &key.Note, &groups, &origins, &key.RateLimit, &key.Enabled, &key.Created, &key.LastUsed, &key.Expires); err != nil {
		return key, err
	}
	if err := json.Unmarshal([]byte(groups), &key.Groups); err != nil {
		return key, err
	}
	return key, json.Unmarshal([]byte(origins), &key.Origins)
}

func encodeList(list []string) string {
	if list == nil {
		return "[]"
	}
	body, _ := json.Marshal(list)
	return string(body)
}

// CreateKey generates a new secret and returns it only after the hash is persisted.
func (s Store) CreateKey(ctx context.Context, input KeyInput) (Key, string, error) {
	return createKey(ctx, s.DB, input)
}

type keyWriter interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func createKey(ctx context.Context, database keyWriter, input KeyInput) (Key, string, error) {
	if err := validateKey(&input); err != nil {
		return Key{}, "", err
	}
	// Rejection sampling keeps all 62 symbols equally probable.
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	random := make([]byte, 32)
	for index := range random {
		var sample [1]byte
		for {
			if _, err := rand.Read(sample[:]); err != nil {
				return Key{}, "", err
			}
			if sample[0] < 248 {
				break
			}
		}
		random[index] = alphabet[sample[0]%62]
	}
	token := "mrd_" + string(random)
	hash := sha256.Sum256([]byte(token))
	key, err := scanKey(database.QueryRowContext(ctx, `INSERT INTO api_keys
		(hash,prefix,name,note,groups_json,origins_json,rate_limit,enabled,created,expires)
		VALUES (?,?,?,?,?,?,?,?,?,?) RETURNING `+keyColumns, hash[:], token[:8], input.Name, input.Note,
		encodeList(input.Groups), encodeList(input.Origins), input.RateLimit, input.Enabled, time.Now().Unix(), input.Expires))
	if err != nil {
		return Key{}, "", fmt.Errorf("inserting API key: %w", err)
	}
	return key, token, nil
}

// Key looks up a submitted API key by hash.
func (s Store) Key(ctx context.Context, token string) (Key, error) {
	if len(token) != 36 || !strings.HasPrefix(token, "mrd_") {
		return Key{}, sql.ErrNoRows
	}
	return s.keyByHash(ctx, sha256.Sum256([]byte(token)))
}

func (s Store) keyByHash(ctx context.Context, hash [sha256.Size]byte) (Key, error) {
	return scanKey(s.readDB().QueryRowContext(ctx, "SELECT "+keyColumns+" FROM api_keys WHERE hash=? AND deleted=0", hash[:]))
}

func (s Store) keyExists(ctx context.Context, id int64) (bool, error) {
	var exists bool
	err := s.readDB().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM api_keys WHERE id=? AND deleted=0)", id).Scan(&exists)
	return exists, err
}

// ListKeys returns operator-visible key metadata.
func (s Store) ListKeys(ctx context.Context) ([]Key, error) {
	rows, err := s.readDB().QueryContext(ctx, "SELECT "+keyColumns+" FROM api_keys WHERE deleted=0 ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []Key{}
	for rows.Next() {
		key, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// UpdateKey updates operator-editable fields without changing the key secret.
func (s Store) UpdateKey(ctx context.Context, id int64, input KeyInput) (Key, error) {
	if err := validateKey(&input); err != nil {
		return Key{}, err
	}
	return scanKey(s.DB.QueryRowContext(ctx, `UPDATE api_keys SET name=?,note=?,groups_json=?,origins_json=?,
		rate_limit=?,enabled=?,expires=? WHERE id=? AND deleted=0 RETURNING `+keyColumns, input.Name, input.Note,
		encodeList(input.Groups), encodeList(input.Origins), input.RateLimit, input.Enabled, input.Expires, id))
}

// DeleteKey revokes and anonymizes a credential while preserving its usage ID.
func (s Store) DeleteKey(ctx context.Context, id int64) error {
	// The placeholder satisfies the unique, non-null hash column and is shorter
	// than the 32-byte hash of a real credential.
	result, err := s.DB.ExecContext(ctx, `UPDATE api_keys SET
		hash=CAST('deleted:' || id AS BLOB), prefix='', name='Deleted key', note='',
		groups_json='[]', origins_json='[]', rate_limit=1, enabled=0, created=0,
		last_used=NULL, expires=NULL, deleted=1 WHERE id=? AND deleted=0`, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return sql.ErrNoRows
	}
	return err
}

// Policy retrieves the group modes and public limits.
func (s Store) Policy(ctx context.Context) (Policy, error) {
	policy := Policy{Groups: map[string]string{}}
	var groups, rate, origins string
	err := s.readDB().QueryRowContext(ctx, `SELECT
		(SELECT json_group_object(grp,mode) FROM policies),
		(SELECT value FROM settings WHERE name='public_rate_limit'),
		(SELECT value FROM settings WHERE name='cors_origins')`).Scan(&groups, &rate, &origins)
	if err != nil {
		return policy, err
	}
	if err := json.Unmarshal([]byte(groups), &policy.Groups); err != nil {
		return policy, err
	}
	policy.PublicRate, err = strconv.Atoi(rate)
	if err != nil {
		return policy, err
	}
	return policy, json.Unmarshal([]byte(origins), &policy.Origins)
}

// SavePolicy atomically updates access settings.
func (s Store) SavePolicy(ctx context.Context, policy Policy) error {
	if !validRate(policy.PublicRate) {
		return Invalid("Enter a valid public rate limit.")
	}
	for _, group := range Groups {
		if mode := policy.Groups[group]; mode != "key" && mode != "public" {
			return Invalid("Each group needs public or key access.")
		}
	}
	if err := validateOrigins(policy.Origins); err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, group := range Groups {
		if _, err := tx.ExecContext(ctx, "UPDATE policies SET mode=? WHERE grp=?", policy.Groups[group], group); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET value=CASE name
		WHEN 'public_rate_limit' THEN ? ELSE ? END WHERE name IN ('public_rate_limit','cors_origins')`,
		strconv.Itoa(policy.PublicRate), encodeList(policy.Origins)); err != nil {
		return err
	}
	return tx.Commit()
}

// SessionSecret returns the configured or locally generated shared session secret.
func (s Store) SessionSecret(ctx context.Context, configured string) ([]byte, error) {
	if configured != "" {
		return []byte(configured), nil
	}
	if _, err := s.DB.ExecContext(ctx, "INSERT OR IGNORE INTO settings (name,value) VALUES ('session_secret',?)", rand.Text()+rand.Text()); err != nil {
		return nil, err
	}
	var secret string
	err := s.DB.QueryRowContext(ctx, "SELECT value FROM settings WHERE name='session_secret'").Scan(&secret)
	return []byte(secret), err
}

// MissingKey reports whether a key lookup returned no row.
func MissingKey(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func (s Store) sessionGeneration(ctx context.Context) (string, error) {
	var generation string
	err := s.readDB().QueryRowContext(ctx, "SELECT value FROM settings WHERE name='admin_session_generation'").Scan(&generation)
	return generation, err
}

func (s Store) revokeSessions(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE settings SET value=CAST(value AS INTEGER)+1 WHERE name='admin_session_generation'")
	return err
}

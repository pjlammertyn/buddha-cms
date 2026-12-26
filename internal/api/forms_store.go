package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Submission represents one stored form submission in SQLite.
type Submission struct {
	ID          int64          `json:"id"`
	ReferenceID string         `json:"reference_id"`
	FormID      string         `json:"form_id"`
	FormTitle   string         `json:"form_title"`
	Data        map[string]any `json:"data"`
	SourcePage  string         `json:"source_page,omitempty"`
	Lang        string         `json:"lang,omitempty"`
	ClientIP    string         `json:"client_ip,omitempty"`
	UserAgent   string         `json:"user_agent,omitempty"`
	CreatedAt   string         `json:"created_at"`
}

// FormSummary aggregates submission counts per form_id.
type FormSummary struct {
	FormID          string `json:"form_id"`
	FormTitle       string `json:"form_title"`
	Count           int64  `json:"count"`
	LatestCreatedAt string `json:"latest_created_at"`
}

// SubmissionStore persists public form submissions in SQLite.
type SubmissionStore struct {
	db *sql.DB
}

// OpenSubmissionStore opens (or initializes) a SQLite database at dbPath.
func OpenSubmissionStore(dbPath string) (*SubmissionStore, error) {
	p := strings.TrimSpace(dbPath)
	if p == "" {
		return nil, errors.New("api: dbPath is required")
	}
	if p != ":memory:" && !strings.HasPrefix(p, "file::memory:") {
		dir := filepath.Dir(p)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("api: create sqlite directory: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", p)
	if err != nil {
		return nil, fmt.Errorf("api: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, stmt := range pragmas {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("api: sqlite pragma %q: %w", stmt, err)
		}
	}

	schemaSQL := `
CREATE TABLE IF NOT EXISTS form_submissions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	reference_id TEXT NOT NULL UNIQUE,
	form_id TEXT NOT NULL,
	form_title TEXT NOT NULL DEFAULT '',
	data_json TEXT NOT NULL,
	source_page TEXT NOT NULL DEFAULT '',
	lang TEXT NOT NULL DEFAULT '',
	client_ip TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_form_submissions_form_created
	ON form_submissions (form_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_form_submissions_created
	ON form_submissions (created_at DESC);
CREATE TABLE IF NOT EXISTS altcha_replays (
	sig_hash TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_altcha_replays_expires
	ON altcha_replays (expires_at);
`
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("api: init sqlite schema: %w", err)
	}

	return &SubmissionStore{db: db}, nil
}

// Close closes the underlying SQLite connection pool.
func (s *SubmissionStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Insert writes a new submission row to SQLite and returns the persisted record.
func (s *SubmissionStore) Insert(ctx context.Context, sub Submission) (Submission, error) {
	if s == nil || s.db == nil {
		return Submission{}, errors.New("api: submission store is closed")
	}
	if strings.TrimSpace(sub.CreatedAt) == "" {
		sub.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if sub.Data == nil {
		sub.Data = map[string]any{}
	}
	rawJSON, err := json.Marshal(sub.Data)
	if err != nil {
		return Submission{}, fmt.Errorf("api: marshal submission data: %w", err)
	}

	res, err := s.db.ExecContext(ctx, `
INSERT INTO form_submissions (reference_id, form_id, form_title, data_json, source_page, lang, client_ip, user_agent, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
`, sub.ReferenceID, sub.FormID, sub.FormTitle, string(rawJSON), sub.SourcePage, sub.Lang, sub.ClientIP, sub.UserAgent, sub.CreatedAt)
	if err != nil {
		return Submission{}, fmt.Errorf("api: insert submission: %w", err)
	}
	id, err := res.LastInsertId()
	if err == nil {
		sub.ID = id
	}
	return sub, nil
}

// ListForms returns distinct form IDs present in SQLite along with counts and latest timestamps.
func (s *SubmissionStore) ListForms(ctx context.Context) ([]FormSummary, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("api: submission store is closed")
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT form_id,
       MAX(form_title) AS form_title,
       COUNT(*) AS cnt,
       MAX(created_at) AS latest_created_at
FROM form_submissions
GROUP BY form_id
ORDER BY latest_created_at DESC, form_id ASC
`)
	if err != nil {
		return nil, fmt.Errorf("api: list forms: %w", err)
	}
	defer rows.Close()

	var out []FormSummary
	for rows.Next() {
		var item FormSummary
		if err := rows.Scan(&item.FormID, &item.FormTitle, &item.Count, &item.LatestCreatedAt); err != nil {
			return nil, fmt.Errorf("api: scan form summary: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("api: iterate form summaries: %w", err)
	}
	if out == nil {
		out = []FormSummary{}
	}
	return out, nil
}

// List returns paginated submissions filtered optionally by formID and substring search q.
func (s *SubmissionStore) List(ctx context.Context, formID, query string, limit, offset int) ([]Submission, int64, error) {
	if s == nil || s.db == nil {
		return nil, 0, errors.New("api: submission store is closed")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	var conditions []string
	var args []any
	if fid := strings.TrimSpace(formID); fid != "" {
		conditions = append(conditions, "form_id = ?")
		args = append(args, fid)
	}
	if q := strings.TrimSpace(query); q != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(q))
		pattern := "%" + escaped + "%"
		conditions = append(conditions, "(LOWER(reference_id) LIKE ? ESCAPE '\\' OR LOWER(form_id) LIKE ? ESCAPE '\\' OR LOWER(form_title) LIKE ? ESCAPE '\\' OR LOWER(data_json) LIKE ? ESCAPE '\\')")
		args = append(args, pattern, pattern, pattern, pattern)
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = "WHERE " + strings.Join(conditions, " AND ")
	}

	var total int64
	countSQL := "SELECT COUNT(*) FROM form_submissions " + whereClause
	if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("api: count submissions: %w", err)
	}

	querySQL := `
SELECT id, reference_id, form_id, form_title, data_json, source_page, lang, client_ip, user_agent, created_at
FROM form_submissions ` + whereClause + `
ORDER BY created_at DESC, id DESC
LIMIT ? OFFSET ?
`
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, querySQL, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("api: list submissions: %w", err)
	}
	defer rows.Close()

	var items []Submission
	for rows.Next() {
		sub, scanErr := scanSubmission(rows)
		if scanErr != nil {
			return nil, 0, scanErr
		}
		items = append(items, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("api: iterate submissions: %w", err)
	}
	if items == nil {
		items = []Submission{}
	}
	return items, total, nil
}

// Get fetches one submission by numeric primary key id.
func (s *SubmissionStore) Get(ctx context.Context, id int64) (*Submission, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("api: submission store is closed")
	}
	row := s.db.QueryRowContext(ctx, `
SELECT id, reference_id, form_id, form_title, data_json, source_page, lang, client_ip, user_agent, created_at
FROM form_submissions
WHERE id = ?
`, id)
	sub, err := scanSubmission(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &sub, nil
}

// ClaimReplay atomically records sigHash in SQLite until now+ttl, pruning expired entries first.
// Returns false if sigHash was already claimed and unexpired, or if maxEntries active rows exist.
func (s *SubmissionStore) ClaimReplay(sigHash string, ttl time.Duration, maxEntries int) bool {
	if s == nil || s.db == nil || strings.TrimSpace(sigHash) == "" {
		return false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().Unix()
	if _, err := tx.Exec(`DELETE FROM altcha_replays WHERE expires_at <= ?`, now); err != nil {
		return false
	}
	if maxEntries > 0 {
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM altcha_replays`).Scan(&count); err != nil {
			return false
		}
		if count >= maxEntries {
			return false
		}
	}
	exp := time.Now().Add(ttl).Unix()
	if exp <= now {
		exp = now + 1
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO altcha_replays (sig_hash, expires_at) VALUES (?, ?)`, sigHash, exp)
	if err != nil {
		return false
	}
	rows, err := res.RowsAffected()
	if err != nil || rows != 1 {
		return false
	}
	return tx.Commit() == nil
}

// Delete removes one submission by numeric primary key id.
func (s *SubmissionStore) Delete(ctx context.Context, id int64) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("api: submission store is closed")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM form_submissions WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("api: delete submission: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, nil
	}
	return affected > 0, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSubmission(scanner rowScanner) (Submission, error) {
	var sub Submission
	var rawJSON string
	if err := scanner.Scan(
		&sub.ID,
		&sub.ReferenceID,
		&sub.FormID,
		&sub.FormTitle,
		&rawJSON,
		&sub.SourcePage,
		&sub.Lang,
		&sub.ClientIP,
		&sub.UserAgent,
		&sub.CreatedAt,
	); err != nil {
		return Submission{}, err
	}
	sub.Data = map[string]any{}
	if strings.TrimSpace(rawJSON) != "" {
		_ = json.Unmarshal([]byte(rawJSON), &sub.Data)
	}
	return sub, nil
}

package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// Store owns the SQLite WAL database using a dedicated single-connection writer
// and a concurrent read-only reader pool.
type Store struct {
	path    string
	writer  *sql.DB
	reader  *sql.DB
	writeMu sync.Mutex
	shared  bool
}

const schemaDDL = `
CREATE TABLE IF NOT EXISTS rooms (
    slug                TEXT PRIMARY KEY,
    title               TEXT NOT NULL,
    topic               TEXT NOT NULL DEFAULT '',
    workspace           TEXT NOT NULL DEFAULT '',
    join_code           TEXT NOT NULL DEFAULT '',
    paused              INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0, 1)),
    archived            INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0, 1)),
    max_auto_turns      INTEGER NOT NULL DEFAULT 12 CHECK (max_auto_turns >= 0),
    auto_turns_used     INTEGER NOT NULL DEFAULT 0 CHECK (auto_turns_used >= 0),
    latest_seq          INTEGER NOT NULL DEFAULT 0 CHECK (latest_seq >= 0),
    human_last_read_seq INTEGER NOT NULL DEFAULT 0 CHECK (human_last_read_seq >= 0),
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS members (
    member_id        TEXT PRIMARY KEY,
    room_slug        TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    agent_id         TEXT NOT NULL,
    display_name     TEXT NOT NULL,
    is_human         INTEGER NOT NULL DEFAULT 0 CHECK (is_human IN (0, 1)),
    role             TEXT NOT NULL DEFAULT '',
    client_type      TEXT NOT NULL DEFAULT 'unknown',
    conversation_ref TEXT NOT NULL DEFAULT '',
    workspace        TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'online'
                     CHECK (status IN ('online', 'listening', 'thinking', 'working', 'idle', 'offline')),
    muted              INTEGER NOT NULL DEFAULT 0 CHECK (muted IN (0, 1)),
    auto_wake          INTEGER NOT NULL DEFAULT 0 CHECK (auto_wake IN (0, 1)),
    removed            INTEGER NOT NULL DEFAULT 0 CHECK (removed IN (0, 1)),
    last_read_seq      INTEGER NOT NULL DEFAULT 0 CHECK (last_read_seq >= 0),
    last_delivered_seq INTEGER NOT NULL DEFAULT 0 CHECK (last_delivered_seq >= 0),
    mcp_session_id     TEXT NOT NULL DEFAULT '',
    joined_at        TEXT NOT NULL,
    last_seen_at     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_members_room_active
    ON members(room_slug, removed);
CREATE INDEX IF NOT EXISTS idx_members_rebind
    ON members(room_slug, agent_id, conversation_ref);
CREATE INDEX IF NOT EXISTS idx_members_session
    ON members(mcp_session_id) WHERE mcp_session_id != '';

CREATE TABLE IF NOT EXISTS messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    room_slug       TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    seq             INTEGER NOT NULL CHECK (seq > 0),
    member_id       TEXT NOT NULL REFERENCES members(member_id),
    author_name     TEXT NOT NULL,
    author_is_human INTEGER NOT NULL DEFAULT 0 CHECK (author_is_human IN (0, 1)),
    kind            TEXT NOT NULL DEFAULT 'chat'
                    CHECK (kind IN ('chat', 'proposal', 'decision', 'pass', 'system')),
    content         TEXT NOT NULL,
    reply_to_seq    INTEGER NULL,
    mentions_json   TEXT NOT NULL DEFAULT '[]',
    is_decision     INTEGER NOT NULL DEFAULT 0 CHECK (is_decision IN (0, 1)),
    commit_sha       TEXT NOT NULL DEFAULT '',
    review_status    TEXT NOT NULL DEFAULT '',
    attachments_json TEXT NOT NULL DEFAULT '[]',
    question_id      TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    UNIQUE(room_slug, seq)
);

CREATE INDEX IF NOT EXISTS idx_messages_room_seq
    ON messages(room_slug, seq);
CREATE INDEX IF NOT EXISTS idx_messages_room_decision
    ON messages(room_slug, is_decision) WHERE is_decision = 1;

CREATE TABLE IF NOT EXISTS attachments (
    id           TEXT PRIMARY KEY,
    room_slug    TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size         INTEGER NOT NULL CHECK (size >= 0),
    kind         TEXT NOT NULL,
    local_path   TEXT NOT NULL,
    created_at   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_attachments_room
    ON attachments(room_slug, created_at);

CREATE TABLE IF NOT EXISTS questions (
    id           TEXT PRIMARY KEY,
    room_slug    TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
    message_seq  INTEGER NOT NULL CHECK (message_seq > 0),
    member_id    TEXT NOT NULL REFERENCES members(member_id),
    author_name  TEXT NOT NULL,
    title        TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    items_json   TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'open'
                 CHECK (status IN ('open', 'answered', 'cancelled')),
    answers_json TEXT NOT NULL DEFAULT '[]',
    answer_note  TEXT NOT NULL DEFAULT '',
    answered_by  TEXT NOT NULL DEFAULT '',
    answer_seq   INTEGER NULL,
    created_at   TEXT NOT NULL,
    answered_at  TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_questions_room_status
    ON questions(room_slug, status, created_at);
CREATE INDEX IF NOT EXISTS idx_questions_room_seq
    ON questions(room_slug, message_seq);
`

func tableColumns(ctx context.Context, db *sql.DB, tableName string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, tableName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func migrateColumns(ctx context.Context, db *sql.DB) error {
	existing, err := tableColumns(ctx, db, "messages")
	if err != nil {
		return fmt.Errorf("inspect messages columns: %w", err)
	}

	if !existing["commit_sha"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN commit_sha TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add commit_sha column: %w", err)
		}
	}
	if !existing["review_status"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN review_status TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add review_status column: %w", err)
		}
	}
	if !existing["attachments_json"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN attachments_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return fmt.Errorf("add attachments_json column: %w", err)
		}
	}
	if !existing["question_id"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN question_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add question_id column: %w", err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_commit ON messages(commit_sha) WHERE commit_sha != ''`); err != nil {
		return fmt.Errorf("create commit index: %w", err)
	}

	roomCols, err := tableColumns(ctx, db, "rooms")
	if err != nil {
		return fmt.Errorf("inspect rooms columns: %w", err)
	}
	if !roomCols["archived"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE rooms ADD COLUMN archived INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0, 1))`); err != nil {
			return fmt.Errorf("add archived column: %w", err)
		}
	}
	if !roomCols["workspace"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE rooms ADD COLUMN workspace TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add workspace column: %w", err)
		}
	}
	if !roomCols["join_code"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE rooms ADD COLUMN join_code TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add join_code column: %w", err)
		}
	}
	if err := backfillRoomJoinCodes(ctx, db); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_rooms_join_code ON rooms(join_code) WHERE join_code != ''`); err != nil {
		return fmt.Errorf("create join_code index: %w", err)
	}

	memberCols, err := tableColumns(ctx, db, "members")
	if err != nil {
		return fmt.Errorf("inspect members columns: %w", err)
	}
	if !memberCols["last_delivered_seq"] {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin add last_delivered_seq tx: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE members ADD COLUMN last_delivered_seq INTEGER NOT NULL DEFAULT 0 CHECK (last_delivered_seq >= 0)`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("add last_delivered_seq column: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE members SET last_delivered_seq = last_read_seq`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("backfill last_delivered_seq: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit last_delivered_seq migration: %w", err)
		}
	}

	if !memberCols["auto_wake"] {
		if _, err := db.ExecContext(ctx, `ALTER TABLE members ADD COLUMN auto_wake INTEGER NOT NULL DEFAULT 0 CHECK (auto_wake IN (0, 1))`); err != nil {
			return fmt.Errorf("add auto_wake column: %w", err)
		}
	}

	// Ensure existing databases allow status='working' in members.status CHECK constraint.
	var membersDDL sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='members'`).Scan(&membersDDL); err != nil {
		return fmt.Errorf("inspect members DDL: %w", err)
	}
	if membersDDL.Valid && !strings.Contains(membersDDL.String, "'working'") {
		if err := migrateMembersWorkingStatus(ctx, db); err != nil {
			return err
		}
	}
	return nil
}

func migrateMembersWorkingStatus(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration conn: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("disable fk for members migration: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `PRAGMA foreign_keys = ON`)
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin members migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE members_new (
			member_id          TEXT PRIMARY KEY,
			room_slug          TEXT NOT NULL REFERENCES rooms(slug) ON DELETE CASCADE,
			agent_id           TEXT NOT NULL,
			display_name       TEXT NOT NULL,
			is_human           INTEGER NOT NULL DEFAULT 0 CHECK (is_human IN (0, 1)),
			role               TEXT NOT NULL DEFAULT '',
			client_type        TEXT NOT NULL DEFAULT 'unknown',
			conversation_ref   TEXT NOT NULL DEFAULT '',
			workspace          TEXT NOT NULL DEFAULT '',
			status             TEXT NOT NULL DEFAULT 'online'
			                   CHECK (status IN ('online', 'listening', 'thinking', 'working', 'idle', 'offline')),
			muted              INTEGER NOT NULL DEFAULT 0 CHECK (muted IN (0, 1)),
			auto_wake          INTEGER NOT NULL DEFAULT 0 CHECK (auto_wake IN (0, 1)),
			removed            INTEGER NOT NULL DEFAULT 0 CHECK (removed IN (0, 1)),
			last_read_seq      INTEGER NOT NULL DEFAULT 0 CHECK (last_read_seq >= 0),
			last_delivered_seq INTEGER NOT NULL DEFAULT 0 CHECK (last_delivered_seq >= 0),
			mcp_session_id     TEXT NOT NULL DEFAULT '',
			joined_at          TEXT NOT NULL,
			last_seen_at       TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create members_new: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO members_new (
			member_id, room_slug, agent_id, display_name, is_human, role, client_type,
			conversation_ref, workspace, status, muted, auto_wake, removed, last_read_seq, last_delivered_seq,
			mcp_session_id, joined_at, last_seen_at
		)
		SELECT
			member_id, room_slug, agent_id, display_name, is_human, role, client_type,
			conversation_ref, workspace, status, muted, auto_wake, removed, last_read_seq, last_delivered_seq,
			mcp_session_id, joined_at, last_seen_at
		FROM members
	`); err != nil {
		return fmt.Errorf("copy members rows: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE members`); err != nil {
		return fmt.Errorf("drop old members table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE members_new RENAME TO members`); err != nil {
		return fmt.Errorf("rename members_new: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_members_room_active ON members(room_slug, removed);
		CREATE INDEX IF NOT EXISTS idx_members_rebind ON members(room_slug, agent_id, conversation_ref);
		CREATE INDEX IF NOT EXISTS idx_members_session ON members(mcp_session_id) WHERE mcp_session_id != '';
	`); err != nil {
		return fmt.Errorf("recreate members indexes: %w", err)
	}
	return tx.Commit()
}

func buildSQLiteDSN(dbPath string, readOnly bool) string {
	if dbPath == ":memory:" {
		return ":memory:?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	}
	slashed := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := &url.URL{
		Scheme: "file",
		Path:   slashed,
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "cache_size(-16000)")
	if readOnly {
		q.Add("_pragma", "query_only(ON)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Open initializes the SQLite WAL database, runs schema migrations, resets stale
// live presence from any prior process run, and ensures the default #general room exists.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if dbPath == "" {
		return nil, domain.NewError(domain.ErrInvalidArgument, "database path must not be empty", "")
	}
	isMem := dbPath == ":memory:"
	if !isMem {
		abs, err := filepath.Abs(dbPath)
		if err != nil {
			return nil, fmt.Errorf("resolve db path: %w", err)
		}
		dbPath = abs
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}

	writer, err := sql.Open("sqlite", buildSQLiteDSN(dbPath, false))
	if err != nil {
		return nil, fmt.Errorf("open writer db: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)

	if err := writer.PingContext(ctx); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("ping writer db: %w", err)
	}

	if !isMem {
		var mode string
		if err := writer.QueryRowContext(ctx, "PRAGMA journal_mode=WAL;").Scan(&mode); err != nil {
			_ = writer.Close()
			return nil, fmt.Errorf("enable WAL mode: %w", err)
		}
	}

	if _, err := writer.ExecContext(ctx, schemaDDL); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	if err := migrateColumns(ctx, writer); err != nil {
		_ = writer.Close()
		return nil, err
	}

	var reader *sql.DB
	if isMem {
		reader = writer
	} else {
		reader, err = sql.Open("sqlite", buildSQLiteDSN(dbPath, true))
		if err != nil {
			_ = writer.Close()
			return nil, fmt.Errorf("open reader db: %w", err)
		}
		reader.SetMaxOpenConns(4)
		reader.SetMaxIdleConns(4)
		if err := reader.PingContext(ctx); err != nil {
			_ = reader.Close()
			_ = writer.Close()
			return nil, fmt.Errorf("ping reader db: %w", err)
		}
	}

	s := &Store{
		path:   dbPath,
		writer: writer,
		reader: reader,
		shared: isMem,
	}

	if err := s.bootstrap(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) bootstrap(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	now := formatTime(time.Now().UTC())
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("bootstrap tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Reset ephemeral live statuses of AI members from previous runs while preserving bindings:
	// recently active members enter 'idle' (away/reconnecting) rather than flashing 'offline' on Hub restarts.
	recentCutoff := formatTime(time.Now().UTC().Add(-20 * time.Minute))
	if _, err := tx.ExecContext(ctx, `
		UPDATE members
		SET status = CASE WHEN last_seen_at >= ? THEN 'idle' ELSE 'offline' END,
		    mcp_session_id = ''
		WHERE is_human = 0 AND removed = 0 AND status != 'offline'
	`, recentCutoff); err != nil {
		return fmt.Errorf("reset ephemeral presence: %w", err)
	}

	// Ensure default #general room exists on fresh databases.
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms`).Scan(&count); err != nil {
		return fmt.Errorf("count rooms: %w", err)
	}
	if count == 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO rooms (slug, title, topic, workspace, join_code, paused, max_auto_turns, auto_turns_used, latest_seq, human_last_read_seq, created_at, updated_at)
			VALUES (?, ?, ?, '', ?, 0, ?, 0, 0, 0, ?, ?)
		`, domain.DefaultRoomSlug, "General", "Default multi-agent discussion room. Introduce your role, workspace, and wait for messages.", domain.NewJoinCode(), domain.DefaultMaxAutoTurns, now, now); err != nil {
			return fmt.Errorf("seed default room: %w", err)
		}
	}

	return tx.Commit()
}

func backfillRoomJoinCodes(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT slug FROM rooms WHERE join_code = ''`)
	if err != nil {
		return fmt.Errorf("query rooms missing join_code: %w", err)
	}
	var missing []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			rows.Close()
			return fmt.Errorf("scan room slug for join_code: %w", err)
		}
		missing = append(missing, slug)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if len(missing) == 0 {
		return nil
	}

	used := make(map[string]bool)
	usedRows, err := db.QueryContext(ctx, `SELECT join_code FROM rooms WHERE join_code != ''`)
	if err == nil {
		for usedRows.Next() {
			var c string
			if usedRows.Scan(&c) == nil && c != "" {
				used[c] = true
			}
		}
		usedRows.Close()
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin backfill join_code tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, slug := range missing {
		var code string
		for attempt := 0; attempt < 32; attempt++ {
			candidate := domain.NewJoinCode()
			if !used[candidate] {
				code = candidate
				used[candidate] = true
				break
			}
		}
		if code == "" {
			return fmt.Errorf("failed to allocate unique join_code for room %s", slug)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms SET join_code = ? WHERE slug = ?`, code, slug); err != nil {
			return fmt.Errorf("backfill join_code for %s: %w", slug, err)
		}
	}
	return tx.Commit()
}

func (s *Store) Path() string {
	return s.path
}

func (s *Store) Close() error {
	var firstErr error
	if !s.shared && s.reader != nil {
		if err := s.reader.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.writer != nil {
		if err := s.writer.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

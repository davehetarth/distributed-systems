package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
)

//go:embed schema.sql
var schemaSQL string

var ErrNotFound = errors.New("not found")

type Album struct {
	AlbumID     string `json:"album_id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
}

type Photo struct {
	PhotoID string `json:"photo_id"`
	AlbumID string `json:"album_id"`
	Seq     int    `json:"seq"`
	Status  string `json:"status"`
	URL     string `json:"url,omitempty"`
	S3Key   string `json:"-"`
}

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// ApplySchema runs schema.sql. RDS has no public endpoint, so the schema
// cannot be applied from a laptop; the service that can already reach the
// database is the natural place. Every statement is CREATE TABLE IF NOT
// EXISTS, so several tasks booting together cannot conflict.
func (s *Store) ApplySchema(ctx context.Context) error {
	for _, stmt := range strings.Split(schemaSQL, ";\n\n") {
		stmt = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(stmt), ";"))
		if stmt == "" || !strings.Contains(strings.ToUpper(stmt), "CREATE") {
			continue
		}
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("applying schema: %w", err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- albums

// UpsertAlbum creates or updates an album. Idempotent by construction: the
// primary key is the client-supplied album_id, so a second PUT with the same
// id updates the existing row rather than inserting a second one.
//
// Returns true if the row was newly created, so the handler can answer 201
// rather than 200. MySQL's RowsAffected is 1 for an insert and 2 for an
// ON DUPLICATE KEY update that actually changed something — but 0 if the
// update changed nothing, which is why this cannot be the sole signal and the
// handler tolerates either status code (the contract accepts both).
//
// seq_counter is deliberately NOT touched here. A re-PUT of an existing album
// must not reset its photo sequence.
func (s *Store) UpsertAlbum(ctx context.Context, a Album) (created bool, err error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO albums (album_id, title, description, owner, seq_counter, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, ?, ?)
		ON DUPLICATE KEY UPDATE
			title = VALUES(title),
			description = VALUES(description),
			owner = VALUES(owner),
			updated_at = VALUES(updated_at)`,
		a.AlbumID, a.Title, a.Description, a.Owner, now, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (s *Store) GetAlbum(ctx context.Context, id string) (Album, error) {
	var a Album
	err := s.db.QueryRowContext(ctx,
		`SELECT album_id, title, description, owner FROM albums WHERE album_id = ?`, id).
		Scan(&a.AlbumID, &a.Title, &a.Description, &a.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// ListAlbums returns every album.
//
// The contract warns that ChaosArena accumulates albums across all scenarios
// including the load tests, so this can be thousands of rows by the end of a
// run. There is no pagination in the API, so everything is returned in one
// response; the slice is preallocated to avoid repeated growth, and only the
// four contract fields are selected so the row size stays small.
func (s *Store) ListAlbums(ctx context.Context) ([]Album, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT album_id, title, description, owner FROM albums`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Album, 0, 1024)
	for rows.Next() {
		var a Album
		if err := rows.Scan(&a.AlbumID, &a.Title, &a.Description, &a.Owner); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- photos

// NextSeq atomically allocates the next per-album sequence number.
//
// This is the heart of the contract's seq requirement, and it is one
// statement on purpose. The obvious implementation —
//
//	SELECT MAX(seq) FROM photos WHERE album_id = ?   -- both read 3
//	INSERT ... seq = 4                               -- both write 4
//
// is a read-modify-write: two concurrent uploads to the same album read the
// same value and allocate the same seq.
//
// LAST_INSERT_ID(expr) sets the session's last-insert-id to expr AND returns
// it, so the increment and the read are a single atomic UPDATE. The value is
// per-connection, so concurrent requests on other connections cannot see each
// other's. One round trip, no SELECT ... FOR UPDATE, and no lock ordering to
// get wrong — the row lock the UPDATE takes is released at statement end
// rather than being held across a transaction.
//
// If the album does not exist yet, a placeholder row is created so uploads to
// an album that has not been PUT still receive a valid sequence.
func (s *Store) NextSeq(ctx context.Context, albumID string) (int, error) {
	// Both statements MUST run on the same connection.
	//
	// LAST_INSERT_ID() is session-scoped, and sql.DB is a pool: calling
	// db.ExecContext then db.QueryRowContext takes two connections, so the
	// SELECT reads whatever the OTHER connection last set. Sequentially the
	// pool usually hands back the same idle connection and it appears to
	// work; under concurrency they diverge, the seq is wrong or zero, and
	// the UNIQUE KEY (album_id, seq) then rejects the insert as a duplicate.
	//
	// db.Conn() pins one connection for the life of this call.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	res, err := conn.ExecContext(ctx,
		`UPDATE albums SET seq_counter = LAST_INSERT_ID(seq_counter + 1) WHERE album_id = ?`,
		albumID)
	if err != nil {
		return 0, err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		// No such album yet. Create a placeholder, then retry the increment.
		// INSERT IGNORE because two concurrent uploads to the same unknown
		// album both land here and one must lose harmlessly.
		now := time.Now().UTC()
		if _, err := conn.ExecContext(ctx, `
			INSERT IGNORE INTO albums
				(album_id, title, description, owner, seq_counter, created_at, updated_at)
			VALUES (?, '', '', '', 0, ?, ?)`, albumID, now, now); err != nil {
			return 0, err
		}
		if _, err := conn.ExecContext(ctx,
			`UPDATE albums SET seq_counter = LAST_INSERT_ID(seq_counter + 1) WHERE album_id = ?`,
			albumID); err != nil {
			return 0, err
		}
	}

	var seq int
	if err := conn.QueryRowContext(ctx, `SELECT LAST_INSERT_ID()`).Scan(&seq); err != nil {
		return 0, err
	}
	if seq < 1 {
		return 0, fmt.Errorf("allocated invalid seq %d for album %s", seq, albumID)
	}
	return seq, nil
}

func (s *Store) InsertPhoto(ctx context.Context, p Photo, s3Key string, size int64) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO photos (album_id, photo_id, seq, status, s3_key, size_bytes, created_at, updated_at)
		VALUES (?, ?, ?, 'processing', ?, ?, ?, ?)`,
		p.AlbumID, p.PhotoID, p.Seq, s3Key, size, now, now)
	return err
}

func (s *Store) GetPhoto(ctx context.Context, albumID, photoID string) (Photo, error) {
	var p Photo
	var url, key sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT album_id, photo_id, seq, status, url, s3_key
		  FROM photos WHERE album_id = ? AND photo_id = ?`, albumID, photoID).
		Scan(&p.AlbumID, &p.PhotoID, &p.Seq, &p.Status, &url, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.URL, p.S3Key = url.String, key.String
	return p, nil
}

// MarkCompleted is called by the worker once the file is in S3.
func (s *Store) MarkCompleted(ctx context.Context, albumID, photoID, url string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE photos SET status = 'completed', url = ?, updated_at = ?
		 WHERE album_id = ? AND photo_id = ?`,
		url, time.Now().UTC(), albumID, photoID)
	return err
}

func (s *Store) MarkFailed(ctx context.Context, albumID, photoID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE photos SET status = 'failed', updated_at = ?
		 WHERE album_id = ? AND photo_id = ?`,
		time.Now().UTC(), albumID, photoID)
	return err
}

// DeletePhoto removes the metadata row and reports the S3 key so the caller
// can delete the file too. Returns ErrNotFound if there was no such row.
func (s *Store) DeletePhoto(ctx context.Context, albumID, photoID string) (string, error) {
	var key sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT s3_key FROM photos WHERE album_id = ? AND photo_id = ?`, albumID, photoID).
		Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM photos WHERE album_id = ? AND photo_id = ?`, albumID, photoID); err != nil {
		return key.String, err
	}
	return key.String, nil
}

// ReclaimStuck marks photos that have been 'processing' for too long as
// 'failed'.
//
// The upload worker is in-process, so a task that is replaced mid-upload
// leaves its photos processing forever with the staged file gone. This is the
// compensating action: it does not recover the photo, but it stops the status
// endpoint reporting a lie indefinitely. Run periodically from main.
func (s *Store) ReclaimStuck(ctx context.Context, olderThan time.Duration) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE photos SET status = 'failed', updated_at = ?
		 WHERE status = 'processing' AND created_at < ?`,
		time.Now().UTC(), time.Now().UTC().Add(-olderThan))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

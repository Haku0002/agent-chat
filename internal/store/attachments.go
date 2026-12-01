package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agent-chat/agent-chat/internal/domain"
)

// AttachmentsDir returns the local disk directory where uploaded attachments are stored.
func (s *Store) AttachmentsDir() string {
	p := strings.TrimSpace(s.path)
	if p == "" || p == ":memory:" || strings.HasPrefix(p, "file:") {
		return filepath.Join(os.TempDir(), "agent-chat-attachments")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Join(filepath.Dir(p), "attachments")
	}
	return filepath.Join(filepath.Dir(abs), "attachments")
}

// SaveAttachment streams an uploaded file safely to disk (enforcing MaxAttachmentSizeBytes)
// and records its metadata in SQLite so both Web UI and local AI agents can inspect it.
func (s *Store) SaveAttachment(ctx context.Context, slug, rawFilename, rawContentType string, r io.Reader) (domain.Attachment, error) {
	norm, err := domain.ValidateSlug(slug)
	if err != nil {
		return domain.Attachment{}, err
	}
	if _, err := s.GetRoom(ctx, norm); err != nil {
		return domain.Attachment{}, err
	}

	safeName := domain.SanitizeAttachmentName(rawFilename)
	attID := domain.NewID("att")
	roomDir := filepath.Join(s.AttachmentsDir(), norm)
	if err := os.MkdirAll(roomDir, 0o755); err != nil {
		return domain.Attachment{}, fmt.Errorf("create attachments dir: %w", err)
	}
	dstPath := filepath.Join(roomDir, attID+"-"+safeName)

	// Peek first 512 bytes for MIME sniffing when client sends empty or generic MIME.
	head := make([]byte, 512)
	nHead, headErr := io.ReadFull(r, head)
	if headErr != nil && !errors.Is(headErr, io.EOF) && !errors.Is(headErr, io.ErrUnexpectedEOF) {
		return domain.Attachment{}, fmt.Errorf("read attachment header: %w", headErr)
	}
	head = head[:nHead]

	detectedMIME := strings.TrimSpace(rawContentType)
	if (detectedMIME == "" || strings.HasPrefix(strings.ToLower(detectedMIME), "application/octet-stream")) && len(head) > 0 {
		detectedMIME = http.DetectContentType(head)
	}
	kind, contentType, _ := domain.ClassifyAttachment(safeName, detectedMIME)

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return domain.Attachment{}, fmt.Errorf("create attachment file: %w", err)
	}

	combined := io.MultiReader(bytes.NewReader(head), r)
	limited := io.LimitReader(combined, domain.MaxAttachmentSizeBytes+1)
	written, copyErr := io.Copy(f, limited)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return domain.Attachment{}, fmt.Errorf("write attachment: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return domain.Attachment{}, fmt.Errorf("close attachment: %w", closeErr)
	}
	if written > domain.MaxAttachmentSizeBytes {
		_ = os.Remove(dstPath)
		return domain.Attachment{}, domain.NewError(
			domain.ErrInvalidArgument,
			fmt.Sprintf("attachment exceeds maximum allowed size (%d MB)", domain.MaxAttachmentSizeBytes>>20),
			"",
		)
	}

	absPath, err := filepath.Abs(dstPath)
	if err != nil {
		absPath = dstPath
	}

	nowTime := time.Now().UTC()
	nowStr := formatTime(nowTime)

	s.writeMu.Lock()
	_, execErr := s.writer.ExecContext(ctx, `
		INSERT INTO attachments (id, room_slug, name, content_type, size, kind, local_path, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, attID, norm, safeName, contentType, written, kind, absPath, nowStr)
	s.writeMu.Unlock()
	if execErr != nil {
		_ = os.Remove(dstPath)
		return domain.Attachment{}, fmt.Errorf("insert attachment: %w", execErr)
	}

	return domain.Attachment{
		ID:          attID,
		RoomSlug:    norm,
		Name:        safeName,
		ContentType: contentType,
		Size:        written,
		Kind:        kind,
		URL:         "/api/v1/attachments/" + attID,
		LocalPath:   absPath,
		CreatedAt:   nowTime,
	}, nil
}

// GetAttachment looks up attachment metadata by ID.
func (s *Store) GetAttachment(ctx context.Context, id string) (domain.Attachment, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.Attachment{}, domain.NewError(domain.ErrInvalidArgument, "attachment id is required", "")
	}
	var (
		a         domain.Attachment
		createdAt string
	)
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, room_slug, name, content_type, size, kind, local_path, created_at
		FROM attachments WHERE id = ?
	`, id).Scan(&a.ID, &a.RoomSlug, &a.Name, &a.ContentType, &a.Size, &a.Kind, &a.LocalPath, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Attachment{}, domain.NewError(domain.ErrInvalidArgument, "attachment not found: "+id, "")
	}
	if err != nil {
		return domain.Attachment{}, fmt.Errorf("get attachment: %w", err)
	}
	a.URL = "/api/v1/attachments/" + a.ID
	a.CreatedAt = parseTime(createdAt)
	return a, nil
}

func loadAttachmentsForRoomTx(ctx context.Context, tx *sql.Tx, slug string, ids []string) ([]domain.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	dedup := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		dedup = append(dedup, id)
	}
	if len(dedup) > domain.MaxAttachmentsPerMessage {
		return nil, domain.NewError(
			domain.ErrInvalidArgument,
			fmt.Sprintf("too many attachments (max %d per message)", domain.MaxAttachmentsPerMessage),
			"",
		)
	}
	out := make([]domain.Attachment, 0, len(dedup))
	for _, id := range dedup {
		var (
			a         domain.Attachment
			createdAt string
		)
		err := tx.QueryRowContext(ctx, `
			SELECT id, room_slug, name, content_type, size, kind, local_path, created_at
			FROM attachments WHERE id = ? AND room_slug = ?
		`, id, slug).Scan(&a.ID, &a.RoomSlug, &a.Name, &a.ContentType, &a.Size, &a.Kind, &a.LocalPath, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.NewError(domain.ErrInvalidArgument, "attachment not found in room: "+id, "")
		}
		if err != nil {
			return nil, fmt.Errorf("load attachment %s: %w", id, err)
		}
		a.URL = "/api/v1/attachments/" + a.ID
		a.CreatedAt = parseTime(createdAt)
		out = append(out, a)
	}
	return out, nil
}

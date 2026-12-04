package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DocumentMeta describes a Document Artifact to export.
type DocumentMeta struct {
	StudentSlug string
	Date        string // YYYY-MM-DD
	Kind        string // "printout" | "bulletin_attachment"
	Title       string
	FileName    string
}

// DocumentSink is the Paperless-agnostic seam for writing PDFs.
type DocumentSink interface {
	Write(ctx context.Context, meta DocumentMeta, data []byte) (string, error)
}

// NoopSink is used when document export is disabled.
type NoopSink struct{}

func (NoopSink) Write(_ context.Context, _ DocumentMeta, _ []byte) (string, error) {
	return "", nil
}

// FilesystemSink writes files atomically (*.tmp -> fsync -> rename) under BaseDir.
type FilesystemSink struct {
	BaseDir      string
	PathTemplate string
}

// NewFilesystemSink constructs an atomic local filesystem sink.
func NewFilesystemSink(baseDir, pathTemplate string) DocumentSink {
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		return NoopSink{}
	}
	if strings.TrimSpace(pathTemplate) == "" {
		pathTemplate = "{student_slug}/{date}_{kind}_{title_slug}.pdf"
	}
	return &FilesystemSink{
		BaseDir:      filepath.Clean(baseDir),
		PathTemplate: pathTemplate,
	}
}

// SHA256Hex returns the lowercase hex SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Write atomically writes data to the rendered path under BaseDir.
func (s *FilesystemSink) Write(_ context.Context, meta DocumentMeta, data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("empty document payload")
	}
	date := meta.Date
	if date == "" {
		date = time.Now().UTC().Format("2006-01-02")
	}
	rel := s.PathTemplate
	rel = strings.ReplaceAll(rel, "{student_slug}", Slug(meta.StudentSlug))
	rel = strings.ReplaceAll(rel, "{date}", Slug(date))
	rel = strings.ReplaceAll(rel, "{kind}", Slug(meta.Kind))
	rel = strings.ReplaceAll(rel, "{title_slug}", Slug(meta.Title))
	rel = filepath.Clean(rel)
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("unsafe rendered document path %q", rel)
	}
	if !strings.HasSuffix(strings.ToLower(rel), ".pdf") {
		rel += ".pdf"
	}

	dest := filepath.Join(s.BaseDir, rel)
	absBase, err := filepath.Abs(s.BaseDir)
	if err != nil {
		return "", err
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(absDest, absBase+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes base directory: %q", dest)
	}

	dir := filepath.Dir(absDest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", dir, err)
	}

	tmpPath := filepath.Join(dir, ".wilmahub-"+uuid.NewString()+".tmp")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, absDest); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("atomic rename: %w", err)
	}
	return absDest, nil
}

var (
	reNonSlug   = regexp.MustCompile(`[^a-z0-9-]+`)
	reMultiDash = regexp.MustCompile(`-{2,}`)
	fiReplacer  = strings.NewReplacer(
		"ä", "a", "ö", "o", "å", "a",
		"Ä", "a", "Ö", "o", "Å", "a",
		" ", "-", "_", "-", "/", "-", "\\", "-",
	)
)

// Slug produces a safe ASCII filename segment normalized for Finnish characters.
func Slug(in string) string {
	s := strings.ToLower(fiReplacer.Replace(strings.TrimSpace(in)))
	s = reNonSlug.ReplaceAllString(s, "-")
	s = reMultiDash.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	if s == "" {
		return "document"
	}
	return s
}

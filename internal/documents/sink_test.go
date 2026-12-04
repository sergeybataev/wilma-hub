package documents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesystemSinkAtomicWriteAndSanitization(t *testing.T) {
	dir := t.TempDir()
	sink := NewFilesystemSink(dir, "{student_slug}/{date}_{kind}_{title_slug}.pdf")

	path, err := sink.Write(context.Background(), DocumentMeta{
		StudentSlug: "../../Evil Ääkkönen",
		Date:        "2026-12-04",
		Kind:        "printout",
		Title:       "Väliarviointi / Syksy 2026",
	}, []byte("%PDF-1.4 test"))
	if err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if !strings.HasPrefix(path, dir+string(filepath.Separator)) {
		t.Fatalf("escaped dir: %s", path)
	}
	if !strings.HasSuffix(path, "evil-aakkonen/2026-12-04_printout_valiarviointi-syksy-2026.pdf") {
		t.Fatalf("unexpected path: %s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "%PDF-1.4 test" {
		t.Fatalf("unexpected content: %q err=%v", string(b), err)
	}
}

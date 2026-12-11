package server

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestEvidenceSearchSavedBody(t *testing.T) {
	text := strings.Repeat("x", (64<<10)-2) + "Ab中文" + strings.Repeat(" ab中文", 120)
	out, err := searchEvidence(t.Context(), strings.NewReader(text), "ab中文")
	if err != nil || !out.Complete || out.TotalMatches != 121 || len(out.Offsets) != 100 || out.Offsets[0] != (64<<10)-2 || out.SearchedBytes != int64(len(text)) {
		t.Fatalf("chunk boundary / UTF-8 / capped navigation: %+v %v", out, err)
	}
	out, err = searchEvidence(t.Context(), strings.NewReader("aaaaa"), "aa")
	if err != nil || out.TotalMatches != 2 || out.Offsets[1] != 2 {
		t.Fatalf("non-overlapping match: %+v %v", out, err)
	}
	out, err = searchEvidence(t.Context(), strings.NewReader("literal .* [tag]"), ".*")
	if err != nil || out.TotalMatches != 1 || out.Offsets[0] != 8 {
		t.Fatalf("regex was interpreted: %+v %v", out, err)
	}
	for _, query := range []string{"", strings.Repeat("x", 513), string([]byte{255})} {
		if _, err := searchEvidence(t.Context(), strings.NewReader(text), query); err == nil {
			t.Fatal("invalid query accepted")
		}
	}
	out, err = searchEvidence(t.Context(), strings.NewReader(text), "absent")
	if err != nil || out.TotalMatches != 0 || !out.Complete || out.Offsets == nil {
		t.Fatalf("empty result: %+v %v", out, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := searchEvidence(ctx, strings.NewReader(text), "x"); !errors.Is(err, context.Canceled) || out.Complete {
		t.Fatalf("cancellation ignored: %+v %v", out, err)
	}
}

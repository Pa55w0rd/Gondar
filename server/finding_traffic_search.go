package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"

	"gondar/db"
)

type evidenceSearch struct {
	Side          string  `json:"side"`
	TotalMatches  int64   `json:"total_matches"`
	Offsets       []int64 `json:"offsets"`
	SearchedBytes int64   `json:"searched_bytes"`
	Complete      bool    `json:"complete"`
}

func foldEvidenceByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// Search immutable, already saved body bytes. ASCII case folding preserves byte
// offsets; matching is literal, non-overlapping and never executes the material.
func searchEvidence(ctx context.Context, reader io.Reader, query string) (out evidenceSearch, err error) {
	out.Offsets = []int64{}
	if query == "" || len(query) > 512 || !utf8.ValidString(query) {
		return out, errors.New("搜索词须为1至512字节的有效文本")
	}
	pattern := []byte(query)
	for i := range pattern {
		pattern[i] = foldEvidenceByte(pattern[i])
	}
	failure := make([]int, len(pattern))
	for i, j := 1, 0; i < len(pattern); i++ {
		for j > 0 && pattern[i] != pattern[j] {
			j = failure[j-1]
		}
		if pattern[i] == pattern[j] {
			j++
		}
		failure[i] = j
	}
	buffer := make([]byte, 64<<10)
	matched := 0
	for {
		if err = ctx.Err(); err != nil {
			return out, err
		}
		n, readErr := reader.Read(buffer)
		for i, raw := range buffer[:n] {
			b := foldEvidenceByte(raw)
			for matched > 0 && b != pattern[matched] {
				matched = failure[matched-1]
			}
			if b == pattern[matched] {
				matched++
			}
			if matched == len(pattern) {
				out.TotalMatches++
				if len(out.Offsets) < 100 {
					out.Offsets = append(out.Offsets, out.SearchedBytes+int64(i+1-len(pattern)))
				}
				matched = 0
			}
		}
		out.SearchedBytes += int64(n)
		if readErr == io.EOF {
			out.Complete = true
			return out, nil
		}
		if readErr != nil {
			return out, readErr
		}
	}
}

func (s *Server) searchFindingTrafficBody(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, false)
	if !ok {
		return
	}
	bid, err := strconv.ParseInt(r.PathValue("binding_id"), 10, 64)
	side, query := r.URL.Query().Get("side"), r.URL.Query().Get("q")
	if err != nil || bid <= 0 || (side != "request" && side != "response") || query == "" || len(query) > 512 || !utf8.ValidString(query) {
		writeErr(w, 400, "请选择请求或响应正文，并提供1至512字节的搜索词")
		return
	}
	store := s.evidenceStore()
	var result evidenceSearch
	err = store.WithBinding(r.Context(), id, bid, func(binding db.FindingTrafficBinding) error {
		body, _, err := store.OpenBody(binding.Snapshot, side)
		if err != nil {
			return err
		}
		defer body.Close()
		result, err = searchEvidence(r.Context(), body, query)
		result.Side = side
		return err
	})
	if err != nil {
		evidenceError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

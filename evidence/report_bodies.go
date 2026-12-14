package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"gondar/db"
)

const maxReportBodyBytes int64 = 64 << 20

// LoadReportBodies reads the immutable bindings frozen by StageFindingsExport.
// A size/integrity/cancellation error fails before any download begins; there is
// no successful head-only fallback or unmarked truncation. No target is fetched.
func (s *Store) LoadReportBodies(ctx context.Context, findings []*db.DBFinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	remaining := maxReportBodyBytes
	for _, f := range findings {
		f.ReportBodies = make(map[int64]db.FindingReportBodies, len(f.TrafficBindings))
		for _, binding := range f.TrafficBindings {
			var bodies db.FindingReportBodies
			for _, side := range []string{"request", "response"} {
				if err := ctx.Err(); err != nil {
					return err
				}
				length := binding.Snapshot.ReqLen
				if side == "response" {
					length = binding.Snapshot.RespLen
				}
				if length < 0 || length > remaining {
					return errors.New("完整报文超过本次报告64MiB上限，请缩小导出范围；没有截断正文")
				}
				body, _, err := s.OpenBody(binding.Snapshot, side)
				if err != nil {
					return err
				}
				data, readErr := io.ReadAll(&reportBodyReader{ctx: ctx, reader: io.LimitReader(body, length+1)})
				closeErr := body.Close()
				if err = errors.Join(readErr, closeErr); err != nil {
					return err
				}
				if int64(len(data)) != length {
					return errors.New("报告原件正文长度变化，未生成不完整报告")
				}
				want := binding.Snapshot.ReqHash
				if side == "response" {
					want = binding.Snapshot.RespHash
				}
				sum := sha256.Sum256(data)
				if hex.EncodeToString(sum[:]) != want {
					return errors.New("报告原件正文摘要变化，未生成不完整报告")
				}
				remaining -= length
				if side == "request" {
					bodies.Request = data
				} else {
					bodies.Response = data
				}
			}
			f.ReportBodies[binding.ID] = bodies
		}
	}
	return nil
}

type reportBodyReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *reportBodyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

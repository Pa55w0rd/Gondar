package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"time"
)

// FindingCLIReceipt is host-authored provenance, never a bill or a hard budget.
// It shares the existing report CAS and archive JSON; no separate accounting row.
type FindingCLIReceipt struct {
	Backend     string   `json:"backend"`
	Attempt     int      `json:"attempt"`
	Snapshot    string   `json:"input_snapshot"`
	Nonce       string   `json:"nonce"`
	CostStatus  string   `json:"cost_status"`
	ReportedUSD *float64 `json:"reported_usd,omitempty"`
}

var cliReceiptHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (d *DB) CompleteFindingReportRecoveryWithCLI(ctx context.Context, job *FindingReportRecovery, report string, review FindingReportReview, receipt FindingCLIReceipt, now time.Time) error {
	sum := sha256.Sum256(job.ReviewVersion)
	if receipt.Backend != "offline_cli" || receipt.Attempt != job.Attempt || receipt.Snapshot != hex.EncodeToString(sum[:]) || !cliReceiptHex.MatchString(receipt.Nonce) {
		return errors.New("CLI复核宿主身份不匹配")
	}
	if receipt.ReportedUSD == nil {
		if receipt.CostStatus != "unknown" {
			return errors.New("CLI费用来源无效")
		}
	} else if receipt.CostStatus != "cli_self_reported_not_invoice" || math.IsNaN(*receipt.ReportedUSD) || math.IsInf(*receipt.ReportedUSD, 0) || *receipt.ReportedUSD < 0 || *receipt.ReportedUSD > 1e6 {
		return errors.New("CLI费用来源无效")
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return d.completeFindingReportRecovery(ctx, job, report, review, now, raw)
}

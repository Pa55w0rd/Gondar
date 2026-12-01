package db

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestFindingCLIReceiptCommitsOnceWithExistingSnapshotCAS(t *testing.T) {
	d, _, fid, now := reportRecoveryFixture(t)
	job := mustReportClaim(t, d, now)
	sum := sha256.Sum256(job.ReviewVersion)
	cost := 0.125
	receipt := FindingCLIReceipt{Backend: "offline_cli", Attempt: job.Attempt, Snapshot: hex.EncodeToString(sum[:]), Nonce: strings.Repeat("a", 64), CostStatus: "cli_self_reported_not_invoice", ReportedUSD: &cost}
	wrong := receipt
	wrong.Snapshot = strings.Repeat("b", 64)
	if err := d.CompleteFindingReportRecoveryWithCLI(t.Context(), job, "合成报告", fixtureReportReview, wrong, now); err == nil {
		t.Fatal("错误快照身份被接受")
	}
	if err := d.CompleteFindingReportRecoveryWithCLI(t.Context(), job, "合成报告", fixtureReportReview, receipt, now); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := d.QueryRow(`SELECT report_review::text FROM findings WHERE id=$1`, fid).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := d.CompleteFindingReportRecoveryWithCLI(t.Context(), job, "重复覆盖", fixtureReportReview, receipt, now); !errors.Is(err, ErrFindingReportRecoveryStale) {
		t.Fatalf("重复回执未被已有CAS拒绝: %v", err)
	}
	if err := d.QueryRow(`SELECT report_review::text FROM findings WHERE id=$1`, fid).Scan(&after); err != nil || before != after {
		t.Fatal("重复结果改变了费用或复核回执")
	}
	var stored struct {
		Receipt FindingCLIReceipt `json:"cli_receipt"`
	}
	if json.Unmarshal([]byte(before), &stored) != nil || stored.Receipt.ReportedUSD == nil || *stored.Receipt.ReportedUSD != cost {
		t.Fatal("费用没有随同一CAS保存")
	}
}

func TestFindingCLIReceiptOldEvidenceAndUnknownCost(t *testing.T) {
	d, _, fid, now := reportRecoveryFixture(t)
	job := mustReportClaim(t, d, now)
	sum := sha256.Sum256(job.ReviewVersion)
	receipt := FindingCLIReceipt{Backend: "offline_cli", Attempt: job.Attempt, Snapshot: hex.EncodeToString(sum[:]), Nonce: strings.Repeat("a", 64), CostStatus: "unknown"}
	if _, err := d.Exec(`UPDATE findings SET evidence_version=evidence_version+1 WHERE id=$1`, fid); err != nil {
		t.Fatal(err)
	}
	if err := d.CompleteFindingReportRecoveryWithCLI(t.Context(), job, "旧报告", fixtureReportReview, receipt, now); !errors.Is(err, ErrFindingReportRecoveryStale) {
		t.Fatalf("旧证据版本被覆盖: %v", err)
	}
	var noReview bool
	var report string
	var version int64
	if err := d.QueryRow(`SELECT report_review IS NULL,report,evidence_version FROM findings WHERE id=$1`, fid).Scan(&noReview, &report, &version); err != nil || !noReview || report != "" || version != job.EvidenceVersion+1 {
		t.Fatalf("冲突时保存了费用/报告或覆盖新证据：no_review=%v report=%q version=%d err=%v", noReview, report, version, err)
	}
}

package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"gondar/agent"
	"gondar/db"
)

func TestReportJobDeadlineZeroAndExplicitPositive(t *testing.T) {
	for _, limit := range []time.Duration{0, 25 * time.Minute} {
		ctx, cancel := reportReviewContext(context.Background(), limit)
		defer cancel()
		deadline, ok := ctx.Deadline()
		if ok != (limit > 0) {
			t.Fatalf("0被强制限时或正值失效: %v %v", limit, deadline)
		}
		if ok && time.Until(deadline) < limit-time.Second {
			t.Fatal("正值被隐藏上限截断")
		}
	}
}

func TestReportCLIUnavailableNeverFallsBackAndCostUnknown(t *testing.T) {
	t.Setenv("GONDAR_REPORT_REVIEW_BACKEND", "cli")
	t.Setenv("GONDAR_REPORT_REVIEW_QUEUE", "")
	s, _, fid, job := reportRecoveryServerFixture(t)
	prov := recoveryReportProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		t.Fatal("CLI缺失时调用了native模型")
		return llm.Message{}, "", llm.Usage{}, nil
	}}
	s.runFindingReportRecovery(context.Background(), job, prov, agent.Config{}, 0)
	f, err := s.m.pg.GetFinding(fid)
	if err != nil || f.ReportReview == nil || f.ReportReview.State != db.ReportReviewUnavailable || f.Evidence != job.Evidence || f.Report == "" {
		t.Fatalf("缺worker未保留并交付原成果: %+v %v", f, err)
	}
	var raw []byte
	if err := s.m.pg.QueryRow(`SELECT report_review->'cli_receipt' FROM findings WHERE id=$1`, fid).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var receipt db.FindingCLIReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.ReportedUSD != nil || receipt.CostStatus != "unknown" {
		t.Fatalf("未提供费用被当成0: %s", raw)
	}
	var unknown bool
	if err := s.m.pg.QueryRow(`SELECT input_tokens IS NULL AND output_tokens IS NULL AND cache_read_tokens IS NULL AND cache_write_tokens IS NULL AND metadata->>'usage_status'='unknown' AND metadata->>'backend'='cli' FROM activity WHERE exploration_id=$1 AND worker='reporter' AND kind='result' ORDER BY id DESC LIMIT 1`, job.ExplorationID).Scan(&unknown); err != nil || !unknown {
		t.Fatalf("CLI活动伪造了0-token测量：%v", err)
	}
}

func TestReportUnlimitedJobRenewsFiniteLeaseWithoutTotalDeadline(t *testing.T) {
	t.Setenv("GONDAR_REPORT_REVIEW_BACKEND", "native")
	s, _, fid, job := reportRecoveryServerFixture(t)
	prov := recoveryReportProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("整job仍有隐藏固定期限")
		}
		if agent.ModelCallBudget(ctx) != 10*time.Minute {
			t.Fatal("0不限job错误移除了单次模型故障保护")
		}
		for _, delta := range []time.Duration{30 * time.Second, 60 * time.Second} {
			now := time.Now().Add(delta)
			valid, err := s.m.pg.RenewFindingReportRecovery(ctx, job, now, reportRecoveryLease)
			if err != nil || !valid {
				t.Fatalf("持续续租失败: %v", err)
			}
			var until time.Time
			if err := s.m.pg.QueryRow(`SELECT report_recovery_lease_until FROM findings WHERE id=$1`, fid).Scan(&until); err != nil || until.Sub(now) > reportRecoveryLease+time.Second || until.Sub(now) < reportRecoveryLease-time.Second {
				t.Fatal("租约被设为无限未来或错误期限")
			}
		}
		return recoveryText(`{"state":"insufficient","reason":"合成既有证据。","references":[]}`, "end_turn")
	}}
	s.runFindingReportRecovery(context.Background(), job, prov, agent.Config{}, 0)
	f, err := s.m.pg.GetFinding(fid)
	if err != nil || f.ReportReview == nil || !strings.Contains(f.ReportReview.Reason, "合成") {
		t.Fatalf("无限job交付失败: %+v %v", f, err)
	}
}

func TestReportPositiveBudgetAboveFaultFallbackReachesCall(t *testing.T) {
	t.Setenv("GONDAR_REPORT_REVIEW_BACKEND", "native")
	s, _, _, job := reportRecoveryServerFixture(t)
	prov := recoveryReportProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < 25*time.Minute-time.Second || agent.ModelCallBudget(ctx) != 25*time.Minute {
			t.Fatal("显式正值仍被10分钟fallback截断")
		}
		return recoveryText(`{"state":"insufficient","reason":"合成明确正值配置。","references":[]}`, "end_turn")
	}}
	s.runFindingReportRecovery(context.Background(), job, prov, agent.Config{}, 25*time.Minute)
}

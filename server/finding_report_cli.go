package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"gondar/agent"
	"gondar/db"
	"gondar/reviewqueue"
)

func reportReviewBackend() string {
	switch strings.TrimSpace(os.Getenv("GONDAR_REPORT_REVIEW_BACKEND")) {
	case "", "native":
		return "native"
	case "cli":
		return "cli"
	default:
		return "invalid"
	}
}

func reviewQueuedFinding(ctx context.Context, job *db.FindingReportRecovery, material []reportRecoveryTraffic) (db.FindingReportReview, *db.FindingCLIReceipt, error) {
	// No provider/profile/key is resolved for this backend. Only the same bounded,
	// redacted, already-saved evidence material crosses the offline file queue.
	req, err := reportRecoveryRequest(job, material, agent.Config{})
	if err != nil {
		return db.FindingReportReview{}, nil, err
	}
	result, receipt, err := (reviewqueue.Client{Queue: os.Getenv("GONDAR_REPORT_REVIEW_QUEUE"), CallLimit: agent.ModelCallBudget(ctx)}).Review(ctx, job.Attempt, reviewqueue.Snapshot(job.ReviewVersion), reportRecoveryInstruction, json.RawMessage(req.Messages[0].Text()))
	var stored *db.FindingCLIReceipt
	if receipt.Nonce != "" {
		stored = &db.FindingCLIReceipt{Backend: "offline_cli", Attempt: job.Attempt, Snapshot: receipt.Snapshot, Nonce: receipt.Nonce, CostStatus: "unknown", ReportedUSD: receipt.CostUSD}
		if receipt.CostUSD != nil {
			stored.CostStatus = "cli_self_reported_not_invoice"
		}
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, reviewqueue.ErrCallTimeout) {
			err = errors.New("report_model_timeout")
		} else if errors.Is(err, context.Canceled) {
			err = errors.New("report_cancelled")
		} else {
			err = errors.New("report_cli_unavailable")
		}
		return db.FindingReportReview{}, stored, err
	}
	raw, _ := json.Marshal(result)
	review, err := parseFindingReportReview(string(raw), material)
	return review, stored, err
}

// Avoid keeping an unnecessary provider alive in the optional queue mode.
func (s *Server) recoveryBackendProvider(job *db.FindingReportRecovery) (llm.Provider, agent.Config) {
	if reportReviewBackend() != "native" {
		return nil, agent.Config{}
	}
	prov, cfg, _ := s.reportRecoveryProvider(job)
	return prov, cfg
}

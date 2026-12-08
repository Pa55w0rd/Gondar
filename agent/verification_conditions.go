package agent

import (
	"encoding/json"

	"gondar/db"
)

// This card is copied from the owning source revision, never from LLM prose.
// Keep exact targets, observations, prerequisites and evidence references intact.
// Legacy ordinary facts have no card; guessing their conditions would fabricate
// evidence. Historical member revisions must be checked against the live ledger.
func verificationCondition(n *db.Node) *db.VerificationRecord {
	if n == nil || n.Kind != db.KindFact {
		return nil
	}
	var p struct {
		Verification *db.VerificationRecord `json:"verification"`
	}
	if json.Unmarshal(n.Payload, &p) != nil || p.Verification == nil || p.Verification.SchemaVersion != 1 {
		return nil
	}
	r := p.Verification
	r.NodeID, r.NodeState, r.CreatedAt = n.ID, n.State, n.CreatedAt
	return r
}

func verificationConditions(ids []int64, nodes map[int64]*db.Node) []*db.VerificationRecord {
	var out []*db.VerificationRecord
	for _, id := range ids {
		if card := verificationCondition(nodes[id]); card != nil {
			out = append(out, card)
		}
	}
	return out
}

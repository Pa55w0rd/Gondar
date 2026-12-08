package agent

import (
	"context"
	"encoding/json"
	"fmt"

	actool "github.com/Autumn-27/norma/tool"
	"gondar/db"
)

func (t *ToolSet) recordCoveragePlan() actool.CoreTool {
	return t.writeExpTool("record_coverage_plan",
		"登记本任务原授权范围内的覆盖计划，与实际验证逐格对账，不发送请求、不扩大授权、不算执行进展。"+
			"发现新接口/输入/身份/技术/变体时add具体格；移除无效计划格须remove稳定id并说明change_reason，旧计划和验证原件保留。"+
			"首次expected_revision=0，之后先读list_verifications返回的coverage.plan_revision再增量修改。每批新增/移除各最多64项。"+
			"计划格没有真实验证仍是not_tested；blocked/missing_prerequisite/inconclusive是缺口。即使计划内全部有证据，也不代表未规划面已覆盖，更不终止持续模式。",
		obj(map[string]any{
			"add":               map[string]any{"type": "array", "maxItems": 64, "items": verificationTargetSchema()},
			"remove":            map[string]any{"type": "array", "maxItems": 64, "items": map[string]any{"type": "string"}, "description": "只移除本任务计划格，不删验证原件"},
			"expected_revision": intp("首次0，后续使用coverage.plan_revision"),
			"change_reason":     str("新增或移除的真实原因，例如新发现接口、身份或已确认不适用"),
		}, "expected_revision", "change_reason"),
		func(ctx context.Context, input json.RawMessage) (actool.Result, error) {
			var in db.CoveragePlanUpdate
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Errorf(fmt.Sprintf("覆盖计划参数无效：%v", err)), nil
			}
			plan, changed, err := t.ts.UpdateCoveragePlan(ctx, in, t.worker)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("保存覆盖计划失败：%v", err)), nil
			}
			return jsonResult(map[string]any{"saved": true, "changed": changed, "plan_revision": plan.Revision, "plan_node_id": plan.NodeID, "planned": len(plan.Cells), "removed_in_revision": len(plan.RemovedIDs), "progress": false, "scope": "仅声明计划；实际验证及缺口见list_verifications.coverage；不改变范围、任务状态或防空转计数"})
		})
}

func coverageFollowups(q *db.CoverageReconciliation) []map[string]any {
	out := []map[string]any{}
	for _, cell := range q.FollowupCandidates {
		if cell.Record != nil {
			cards := verificationFollowups(&db.VerificationPage{Cases: []*db.VerificationRecord{cell.Record}})
			if len(cards) > 0 {
				cards[0]["planned"] = cell.Planned
				out = append(out, cards[0])
			}
		} else {
			out = append(out, map[string]any{"verification_id": cell.ID, "target": cell.Target, "state": db.VerificationNotTested, "planned": cell.Planned, "recorded": false, "next_step": "该计划格尚无验证原件。先核对原授权、前提与既有材料，再派发可执行步骤；不能把计划当已执行。"})
		}
	}
	return out
}

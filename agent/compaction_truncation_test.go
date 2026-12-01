package agent

import (
	"fmt"
	"os"
	"testing"

	"gondar/db"
)

func TestCompressionTruncatedBodyNeverFoldsOrCaches(t *testing.T) {
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("截断摘要的折叠回归需要显式专用 GONDAR_PG_DSN")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := d.EnsureTaskArtifactsTable(); err != nil {
		t.Fatal(err)
	}
	for _, stop := range []string{"length", "max_tokens", "max_output_tokens"} {
		t.Run(stop, func(t *testing.T) {
			task, err := d.CreateTask("截断压缩合成夹具", "只处理合成节点", nil, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { d.DeleteTaskCascade(task.ID, true, true) })
			es := d.Exploration(task.ExplorationID)
			var members []int64
			for i := 0; i < 2; i++ {
				id, err := es.AddNode(db.KindFact, map[string]any{"summary": fmt.Sprintf("合成观察%d", i), "evidence": "原件不可变"}, 5, "confirmed", "fixture", nil)
				if err != nil {
					t.Fatal(err)
				}
				members = append(members, id)
			}
			g, nodes, err := loadColdGraph(es)
			if err != nil {
				t.Fatal(err)
			}
			original := map[int64]string{}
			for _, id := range members {
				original[id] = string(nodes[id].Payload)
			}
			versions, err := es.ContentVersions()
			if err != nil {
				t.Fatal(err)
			}
			p := &fakeProvider{
				reply: func(call, _ int, _ string) string {
					if call == 0 {
						return "非空但尚未完整写完的摘要"
					}
					return "重试后完整摘要"
				},
				stop: func(call int) string {
					if call == 0 {
						return stop
					}
					return "end_turn"
				},
			}
			c := NewCompactor(p, "fixture")
			folded := c.foldBlock(t.Context(), es, g, block{Members: members}, nodes, versions, 1)
			covered, err := es.CoveredMembers()
			if err != nil {
				t.Fatal(err)
			}
			digests, err := es.ListByKind(db.KindDigest, 10)
			if err != nil {
				t.Fatal(err)
			}
			if folded || len(covered) != 0 || len(digests) != 0 || len(c.chunkCache) != 0 {
				t.Fatalf("截断正文被折叠或缓存：folded=%v covered=%d digests=%d cached=%d", folded, len(covered), len(digests), len(c.chunkCache))
			}
			if !c.foldBlock(t.Context(), es, g, block{Members: members}, nodes, versions, 1) || p.callCount() != 2 {
				t.Fatalf("截断后重试没有重新调用并成功：calls=%d", p.callCount())
			}
			covered, err = es.CoveredMembers()
			if err != nil || len(covered) != 2 {
				t.Fatalf("完整重试未产生有效摘要：covered=%v err=%v", covered, err)
			}
			for _, id := range members {
				got, err := es.GetNode(id)
				if err != nil || got == nil || got.State != "confirmed" || string(got.Payload) != original[id] {
					t.Fatalf("原节点被修改或丢弃：id=%d err=%v", id, err)
				}
			}
		})
	}
}

func TestCompressionUnknownStopRemainsCompatible(t *testing.T) {
	for _, stop := range []string{"", "provider_specific_done"} {
		t.Run(stop, func(t *testing.T) {
			p := &fakeProvider{reply: func(int, int, string) string { return "兼容的完整摘要" }, stop: func(int) string { return stop }}
			c := NewCompactor(p, "fixture")
			nodes := map[int64]*db.Node{1: compressionTestNode(1, "合成原件")}
			for i := 0; i < 2; i++ {
				if _, err := c.compress(t.Context(), &coldGraph{}, block{Members: []int64{1}}, nodes); err != nil {
					t.Fatalf("未知或空stop被过宽拒绝：%v", err)
				}
			}
			if p.callCount() != 1 {
				t.Fatalf("合法成功结果未复用：calls=%d", p.callCount())
			}
		})
	}
}

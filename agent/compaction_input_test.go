package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"gondar/db"
)

func compressionTestNode(id int64, text string) *db.Node {
	payload, _ := json.Marshal(map[string]string{"summary": text})
	return &db.Node{ID: id, Kind: db.KindFact, State: "confirmed", Payload: payload}
}

func TestCompressionLargeSingleNodeAndAnchorsKeepOriginal(t *testing.T) {
	text := strings.Repeat("保留真实证据与引用。", 100000)
	nodes := map[int64]*db.Node{1: compressionTestNode(1, text)}
	original := string(nodes[1].Payload)
	anchors := make([]int64, 100)
	for i := range anchors {
		anchors[i] = int64(i + 100)
		nodes[anchors[i]] = compressionTestNode(anchors[i], text[:100000])
	}
	p := &fakeProvider{reply: func(int, int, string) string { return "有引用的摘要" }}
	c := NewCompactor(p, "fixture")
	_, err := c.compressChunked(t.Context(), &coldGraph{}, block{Members: []int64{1}, Anchors: anchors}, nodes)
	if err != nil {
		t.Fatal(err)
	}
	in := p.snapshotCalls()[0].Input
	if len(in) > compactionInputBytes || !utf8.ValidString(in) || !strings.Contains(in, "原文保留于节点 #1") {
		t.Fatalf("输入未安全限额: bytes=%d utf8=%v", len(in), utf8.ValidString(in))
	}
	if string(nodes[1].Payload) != original {
		t.Fatal("压缩修改了原证据")
	}
}

func TestCompressionChunksByByteBudgetAndKeepsEveryMember(t *testing.T) {
	p := &fakeProvider{reply: func(int, int, string) string { return "摘要" }}
	c := NewCompactor(p, "fixture")
	c.SetMaxBlockMembers(100)
	nodes := map[int64]*db.Node{}
	var members []int64
	for id := int64(1); id <= 40; id++ {
		members = append(members, id)
		nodes[id] = compressionTestNode(id, strings.Repeat("中文材料", 10000))
	}
	if _, err := c.compressChunked(t.Context(), &coldGraph{}, block{Members: members}, nodes); err != nil {
		t.Fatal(err)
	}
	calls := p.snapshotCalls()
	if len(calls) < 2 {
		t.Fatal("只按节点数量切块，忽略了输入大小")
	}
	seen := map[int64]bool{}
	for _, call := range calls {
		if len(call.Input) > c.compressionInputBytes() {
			t.Fatal("单请求超预算")
		}
		for _, id := range members {
			if strings.Contains(call.Input, fmt.Sprintf("- #%d [", id)) {
				seen[id] = true
			}
		}
	}
	if len(seen) != len(members) {
		t.Fatalf("丢失成员：%d/%d", len(seen), len(members))
	}
}

func TestCompressionRetryReusesOnlySuccessfulUnchangedChunks(t *testing.T) {
	var failed atomic.Bool
	p := &fakeProvider{reply: func(_ int, _ int, input string) string {
		if strings.Contains(input, "- #5 [") && !failed.Swap(true) {
			return ""
		}
		return "摘要"
	}}
	c := NewCompactor(p, "fixture")
	c.SetMaxBlockMembers(2)
	nodes := map[int64]*db.Node{}
	for id := int64(1); id <= 6; id++ {
		nodes[id] = compressionTestNode(id, "已保存观察")
	}
	b := block{Members: []int64{1, 2, 3, 4, 5, 6}}
	if _, err := c.compressChunked(t.Context(), &coldGraph{}, b, nodes); err == nil {
		t.Fatal("应保留失败")
	}
	if _, err := c.compressChunked(t.Context(), &coldGraph{}, b, nodes); err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 4 {
		t.Fatalf("成功子块被重复调用: %d", p.callCount())
	}
	nodes[1] = compressionTestNode(1, "观察已经更新")
	if _, err := c.compressChunked(t.Context(), &coldGraph{}, b, nodes); err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 5 {
		t.Fatalf("内容更新未使对应缓存失效: %d", p.callCount())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.compress(ctx, &coldGraph{}, b, nodes); err == nil {
		t.Fatal("缓存绕过了取消")
	}
}

func TestCompressionReservesConfiguredModelWindow(t *testing.T) {
	p := &fakeProvider{reply: func(int, int, string) string { return "摘要" }}
	c := NewCompactor(p, "fixture")
	c.SetContextWindow(32000)
	_, err := c.compress(t.Context(), &coldGraph{}, block{Members: []int64{1}}, map[int64]*db.Node{1: compressionTestNode(1, "观察")})
	if err != nil {
		t.Fatal(err)
	}
	call := p.snapshotCalls()[0]
	if call.MaxTokens > 16000 || len(call.Input)+len(compressionSystemPrompt)+call.MaxTokens+2048 > 32000 {
		t.Fatal("未为输入/输出预留上下文")
	}
}

func TestCompressionImpossibleWindowNeverCallsProvider(t *testing.T) {
	p := &fakeProvider{reply: func(int, int, string) string { return "不应调用" }}
	c := NewCompactor(p, "fixture")
	c.SetContextWindow(128)
	nodes := map[int64]*db.Node{1: compressionTestNode(1, "观察")}
	original := string(nodes[1].Payload)
	_, err := c.compress(t.Context(), &coldGraph{}, block{Members: []int64{1}}, nodes)
	if err == nil || !strings.Contains(err.Error(), "原节点保留") || p.callCount() != 0 {
		t.Fatalf("不可能容纳指令与输出的窗口仍发请求：calls=%d err=%v", p.callCount(), err)
	}
	if string(nodes[1].Payload) != original {
		t.Fatal("窗口不足修改了原证据")
	}
}

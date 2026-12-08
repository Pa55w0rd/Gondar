package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"gondar/db"
)

const (
	compactionInputBytes   = 64 << 10
	compactionNodeBytes    = 4096
	compactionContextBytes = 12 << 10
	compactionCacheBytes   = 8 << 20
	compactionCacheEntries = 64
)

type compressionCacheEntry struct {
	body string
	at   time.Time
}

func compressionText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := limit
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

func compressionSummary(n *db.Node, limit int) string {
	text := nodeSummary(n)
	if len(text) <= limit {
		return text
	}
	note := fmt.Sprintf("…（原文保留于节点 #%d）", n.ID)
	return compressionText(text, max(0, limit-len(note))) + note
}

func (c *Compactor) compressionOutputTokens() int {
	n := c.outTokens
	if n <= 0 {
		n = defaultCompactionTokens
	}
	if c.contextWindow > 0 {
		n = min(n, max(1, c.contextWindow/2))
	}
	return n
}

func (c *Compactor) compressionInputBytes() int {
	n := compactionInputBytes
	if c.contextWindow > 0 {
		// Byte accounting deliberately overestimates ordinary text token use.
		// Instructions and output are reserved separately, never silently removed.
		n = min(n, max(0, c.contextWindow-c.compressionOutputTokens()-len(compressionSystemPrompt)-2048))
	}
	return n
}

func (c *Compactor) compressionBlocks(b block, nodes map[int64]*db.Node) []block {
	maxMembers := c.maxBlockMembers
	if maxMembers <= 0 {
		maxMembers = defaultCompactionMaxMembers
	}
	budget := max(128, c.compressionInputBytes()-compactionContextBytes)
	var out []block
	var members []int64
	size := 0
	for _, id := range b.Members {
		n := len(compressionSummary(nodes[id], compactionNodeBytes)) + 192
		if card := verificationCondition(nodes[id]); card != nil {
			raw, _ := json.Marshal(card)
			n += len(raw) + 128
		}
		if len(members) > 0 && (len(members) >= maxMembers || size+n > budget) {
			out = append(out, block{Members: members, Anchors: b.Anchors})
			members, size = nil, 0
		}
		members = append(members, id)
		size += n
	}
	if len(members) > 0 || len(out) == 0 {
		out = append(out, block{Members: members, Anchors: b.Anchors})
	}
	return out
}

func (c *Compactor) compressionCacheKey(input string, tokens int, b block, nodes map[int64]*db.Node) [32]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%s\x00%s", c.model, tokens, compressionSystemPrompt, input)
	for _, ids := range [][]int64{b.Members, b.Anchors} {
		for _, id := range ids {
			fmt.Fprintf(h, "\x00%d:", id)
			if n := nodes[id]; n != nil {
				h.Write(n.Payload)
			}
		}
	}
	var key [32]byte
	copy(key[:], h.Sum(nil))
	return key
}

func (c *Compactor) cachedCompression(key [32]byte) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.chunkCache[key]
	if ok && time.Since(e.at) > time.Hour {
		delete(c.chunkCache, key)
		c.chunkCacheBytes -= len(e.body)
		return "", false
	}
	return e.body, ok
}

func (c *Compactor) cacheCompression(key [32]byte, body string) {
	if len(body) > compactionCacheBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.chunkCache == nil {
		c.chunkCache = make(map[[32]byte]compressionCacheEntry)
	}
	if old, ok := c.chunkCache[key]; ok {
		c.chunkCacheBytes -= len(old.body)
		delete(c.chunkCache, key)
	}
	for len(c.chunkCache) >= compactionCacheEntries || c.chunkCacheBytes+len(body) > compactionCacheBytes {
		var oldest [32]byte
		var at time.Time
		for k, e := range c.chunkCache {
			if at.IsZero() || e.at.Before(at) {
				oldest, at = k, e.at
			}
		}
		c.chunkCacheBytes -= len(c.chunkCache[oldest].body)
		delete(c.chunkCache, oldest)
	}
	c.chunkCache[key] = compressionCacheEntry{body: body, at: time.Now()}
	c.chunkCacheBytes += len(body)
}

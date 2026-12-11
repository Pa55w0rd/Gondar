import assert from "node:assert/strict";
import test from "node:test";
import { evidenceTextMatches } from "./evidence-search.ts";

test("saved material search is literal, ASCII case insensitive and non-overlapping", () => {
  assert.deepEqual(evidenceTextMatches("Ab中文 ab中文", "aB中文"), [0, 5]);
  assert.deepEqual(evidenceTextMatches("aaaaa", "aa"), [0, 2]);
  assert.deepEqual(evidenceTextMatches("literal .* <script>", ".*"), [8]);
  assert.deepEqual(evidenceTextMatches("evidence", ""), []);
  assert.deepEqual(evidenceTextMatches("İIıi", "i"), [1, 3]);
});

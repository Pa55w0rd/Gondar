/** Literal, non-overlapping matches. ASCII folding matches the saved-body API. */
export function evidenceTextMatches(text: string, query: string): number[] {
  if (!query) return [];
  const fold = (value: string) => value.replace(/[A-Z]/g, (letter) => letter.toLowerCase());
  const source = fold(text),
    needle = fold(query),
    offsets: number[] = [];
  for (let start = 0; start <= source.length - needle.length; ) {
    const index = source.indexOf(needle, start);
    if (index < 0) break;
    offsets.push(index);
    start = index + needle.length;
  }
  return offsets;
}

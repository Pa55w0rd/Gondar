export function parseTaskMaxRounds(value: string): number | null {
  if (value.trim() === "") return null;
  const limit = Number(value);
  if (!Number.isInteger(limit) || limit < 0 || limit > 500) {
    throw new Error("规划轮数必须为0至500的整数，留空继承全局，0表示不限轮数");
  }
  return limit;
}

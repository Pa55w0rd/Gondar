package db

import "fmt"

// A nil limit inherits the global automatic-finish budget; zero disables only
// its round limit. Progress and fault protections remain independent.
func ValidateTaskMaxRounds(limit *int) error {
	if limit != nil && (*limit < 0 || *limit > 500) {
		return fmt.Errorf("规划轮数必须为0至500，null表示继承全局，0表示不限轮数")
	}
	return nil
}

func normalizeArchivedMaxRounds(row map[string]any) error {
	value, present := row["max_rounds"]
	if !present || value == nil {
		row["max_rounds"] = nil
		return nil
	}
	limit, ok := jsonInt64(value)
	if !ok || limit < 0 || limit > 500 {
		return fmt.Errorf("%w: 归档规划轮数无效", ErrTaskArchiveFormatMismatch)
	}
	row["max_rounds"] = limit
	return nil
}

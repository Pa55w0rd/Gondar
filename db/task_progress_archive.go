package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
)

// Progress was not packaged by older archives. An absent optional table keeps
// any existing hot-store checkpoint; a new package can restore it independently.
func restoreTaskProgress(tx *sql.Tx, raw json.RawMessage, taskID int64) error {
	if len(raw) == 0 {
		return nil
	}
	var rows []TaskProgress
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	if len(rows) != 1 {
		return fmt.Errorf("%w: task progress must contain one row", ErrTaskArchiveFormatMismatch)
	}
	p := rows[0]
	if p.TaskID != strconv.FormatInt(taskID, 10) || p.RoundNo < 0 || p.StartedRoundNo < 0 || p.IdleRounds < 0 || p.FactCount < 0 || p.FindingCount < 0 || p.TestedCount < 0 {
		return fmt.Errorf("%w: invalid task progress", ErrTaskArchiveFormatMismatch)
	}
	if p.StartedRoundNo < p.RoundNo {
		p.StartedRoundNo = p.RoundNo
	}
	_, err := tx.Exec(`INSERT INTO task_progress(task_id,round_no,started_round_no,idle_rounds,fact_count,finding_count,tested_count)
VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(task_id) DO UPDATE SET
round_no=GREATEST(task_progress.round_no,EXCLUDED.round_no),
started_round_no=GREATEST(task_progress.started_round_no,EXCLUDED.started_round_no),
idle_rounds=GREATEST(task_progress.idle_rounds,EXCLUDED.idle_rounds),
fact_count=GREATEST(task_progress.fact_count,EXCLUDED.fact_count),
finding_count=GREATEST(task_progress.finding_count,EXCLUDED.finding_count),
tested_count=GREATEST(task_progress.tested_count,EXCLUDED.tested_count),updated_at=now()`, p.TaskID, p.RoundNo, p.StartedRoundNo, p.IdleRounds, p.FactCount, p.FindingCount, p.TestedCount)
	return err
}

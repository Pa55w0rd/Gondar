package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// TaskProgress 是一个任务的自动收尾进度快照（v0.5.0）。每个常规规划轮由引擎
// 记录一次；idle_rounds 连续零增长达到阈值且 frontier 抽干时自动收尾。
type TaskProgress struct {
	TaskID         string    `json:"task_id"`
	RoundNo        int64     `json:"round_no"`
	StartedRoundNo int64     `json:"started_round_no"`
	IdleRounds     int       `json:"idle_rounds"`
	FactCount      int64     `json:"fact_count"`
	FindingCount   int64     `json:"finding_count"`
	TestedCount    int64     `json:"tested_count"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// RecordTaskProgress 记录一轮进度。round 必须单调递增：迟到的旧轮次（round <=
// 已记录值）直接返回当前 idle，不重复计数。计数任一增长 → idle 归零；否则 +1。
func (d *DB) RecordTaskProgress(taskID string, round, facts, findings, tested int64) (int, error) {
	var idle int
	err := d.QueryRow(`
INSERT INTO task_progress(task_id,round_no,idle_rounds,fact_count,finding_count,tested_count,updated_at)
VALUES($1,$2,0,$3,$4,$5,now())
ON CONFLICT (task_id) DO UPDATE SET
    idle_rounds = CASE
        WHEN EXCLUDED.round_no <= task_progress.round_no THEN task_progress.idle_rounds
        WHEN EXCLUDED.fact_count    > task_progress.fact_count
          OR EXCLUDED.finding_count > task_progress.finding_count
          OR EXCLUDED.tested_count  > task_progress.tested_count THEN 0
        ELSE task_progress.idle_rounds + 1
    END,
    fact_count = CASE
        WHEN EXCLUDED.round_no > task_progress.round_no
        THEN GREATEST(task_progress.fact_count, EXCLUDED.fact_count)
        ELSE task_progress.fact_count END,
    finding_count = CASE
        WHEN EXCLUDED.round_no > task_progress.round_no
        THEN GREATEST(task_progress.finding_count, EXCLUDED.finding_count)
        ELSE task_progress.finding_count END,
    tested_count = CASE
        WHEN EXCLUDED.round_no > task_progress.round_no
        THEN GREATEST(task_progress.tested_count, EXCLUDED.tested_count)
        ELSE task_progress.tested_count END,
    round_no = GREATEST(task_progress.round_no, EXCLUDED.round_no),
    updated_at = now()
RETURNING idle_rounds`, taskID, round, facts, findings, tested).Scan(&idle)
	return idle, err
}

// GetTaskProgress 读取进度快照（不存在返回 nil, nil）。
func (d *DB) GetTaskProgress(taskID string) (*TaskProgress, error) {
	var p TaskProgress
	err := d.QueryRow(`
SELECT task_id,round_no,started_round_no,idle_rounds,fact_count,finding_count,tested_count,updated_at
FROM task_progress WHERE task_id=$1`, taskID).
		Scan(&p.TaskID, &p.RoundNo, &p.StartedRoundNo, &p.IdleRounds, &p.FactCount, &p.FindingCount, &p.TestedCount, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

var (
	ErrPlannerRoundLimit    = errors.New("本次运行的规划轮数已用尽")
	ErrPlannerRoundInactive = errors.New("任务当前不可开始规划")
)

// ReserveTaskPlannerRound charges a bounded round before any model call. The
// task row lock follows admission's lock order; completed progress is untouched.
// afterRound preserves live-process numbering if a global limit was just enabled.
func (d *DB) ReserveTaskPlannerRound(ctx context.Context, taskID string, afterRound, limit int64) (int64, error) {
	if limit <= 0 || limit > 500 || afterRound < 0 {
		return 0, fmt.Errorf("invalid bounded planner round reservation")
	}
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil {
		return 0, err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var status string
	var paused, queued bool
	if err := tx.QueryRowContext(ctx, `SELECT status,paused,queued FROM tasks WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&status, &paused, &queued); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrPlannerRoundInactive
		}
		return 0, err
	}
	if paused || queued || IsTerminal(status) {
		return 0, ErrPlannerRoundInactive
	}
	if err := ensureTaskExtensionMutable(tx, id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_progress(task_id) VALUES($1) ON CONFLICT(task_id) DO NOTHING`, taskID); err != nil {
		return 0, err
	}
	var round int64
	var reserved bool
	if err := tx.QueryRowContext(ctx, `WITH prior AS (
 SELECT GREATEST(round_no,started_round_no,$2) AS used FROM task_progress WHERE task_id=$1 FOR UPDATE
) UPDATE task_progress current SET
started_round_no=prior.used+CASE WHEN prior.used<$3 THEN 1 ELSE 0 END,updated_at=now()
FROM prior WHERE current.task_id=$1 RETURNING current.started_round_no,prior.used<$3`, taskID, afterRound, limit).Scan(&round, &reserved); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if !reserved {
		return 0, ErrPlannerRoundLimit
	}
	return round, nil
}

// ResetTaskProgress 归零 idle（新增目标/提示、任务复活时调用）。保留计数基线，
// 下一轮即使无增长也只从 0 重新累计。
func (d *DB) ResetTaskProgress(taskID string) error {
	_, err := d.Exec(`UPDATE task_progress SET idle_rounds=0, updated_at=now() WHERE task_id=$1`, taskID)
	return err
}

// DeleteTaskProgress 任务删除时清理。
func (d *DB) DeleteTaskProgress(taskID string) error {
	_, err := d.Exec(`DELETE FROM task_progress WHERE task_id=$1`, taskID)
	return err
}

// CountExplorationProgress 精确统计某探索图的 fact/finding 数（不用列表上限）。
// 纯覆盖计划不是执行成果，不因计划增删重置任务防空转的空闲轮数。
func (d *DB) CountExplorationProgress(expID int64) (facts, findings int64, err error) {
	err = d.QueryRow(`
SELECT COUNT(*) FILTER (WHERE kind='fact' AND NOT (payload ? 'coverage_plan')), COUNT(*) FILTER (WHERE kind='finding')
FROM exploration_nodes WHERE exploration_id=$1`, expID).Scan(&facts, &findings)
	return
}

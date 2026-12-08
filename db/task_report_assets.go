package db

import "context"

// TaskReportAssets reads the visible counts and a bounded sample for each type
// in one snapshot. The task assets page uses direct association in the default
// mode and the scope intersection in task_sources mode.
func (s *AssetStore) TaskReportAssets(ctx context.Context, taskID int64, types []string, sampleLimit int) (map[string]int, map[string][]*Asset, error) {
	rows, err := s.db.QueryContext(ctx, `WITH `+taskAssetContextCTE+`,
report_scope AS (
 SELECT a.id, a.type, a.last_seen
 FROM assets a JOIN tasks t ON t.id=$1 AND t.deleted_at IS NULL
 WHERE t.asset_context_mode='declared_scope' AND $1=ANY(a.task_ids) AND a.type=ANY($2)
 UNION ALL
 SELECT a.id, a.type, a.last_seen
 FROM assets a JOIN execution_assets e ON e.id=a.id
 WHERE (SELECT mode FROM context_config)='task_sources' AND a.type=ANY($2)
),
report_counts AS (
 SELECT type, count(*) AS total FROM report_scope GROUP BY type
)
SELECT c.type, c.total, COALESCE(a.id,0), COALESCE(a.url,''), COALESCE(a.domain,''),
       COALESCE(a.ip,''), COALESCE(a.root_domain,''), a.port
FROM report_counts c
LEFT JOIN LATERAL (
 SELECT r.id, r.last_seen FROM report_scope r WHERE r.type=c.type
 ORDER BY r.last_seen DESC, r.id DESC LIMIT $3
) sample ON true
LEFT JOIN assets a ON a.id=sample.id
ORDER BY c.type, sample.last_seen DESC, sample.id DESC`, taskID, types, sampleLimit)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	samples := map[string][]*Asset{}
	for rows.Next() {
		var asset Asset
		var total int
		if err := rows.Scan(&asset.Type, &total, &asset.ID, &asset.URL, &asset.Domain, &asset.IP, &asset.RootDomain, &asset.Port); err != nil {
			return nil, nil, err
		}
		counts[asset.Type] = total
		if asset.ID > 0 {
			samples[asset.Type] = append(samples[asset.Type], &asset)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return counts, samples, nil
}

package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// TrafficProtection is a conservative deletion boundary, not an ownership claim.
// Traffic captured during an unfinished task is pinned even before its host has
// been registered. Explicit IDs and exact task hosts additionally protect older
// material. Ambiguous rows are retained rather than inferred to be disposable.
type TrafficProtection struct {
	IDs          map[string]bool
	Hosts        map[string]bool
	Domains      []string
	Networks     []netip.Prefix
	CaptureSince int64
	All          bool
	Tasks        int
}

func (p TrafficProtection) Protects(id, host string, ts int64) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if p.All || ts <= 0 || p.IDs[id] || p.Hosts[host] || (p.CaptureSince > 0 && ts >= p.CaptureSince) {
		return true
	}
	for _, domain := range p.Domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	if ip, e := netip.ParseAddr(host); e == nil {
		for _, network := range p.Networks {
			if network.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// WithTrafficProtection freezes references and task lifecycle while the caller
// commits a bounded traffic deletion. The callback must use TryLock for the
// traffic writer: archives can already hold that writer before entering PG.
func (d *DB) WithTrafficProtection(ctx context.Context, fn func(TrafficProtection) error) error {
	return d.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, `SET LOCAL lock_timeout='1500ms'`); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `LOCK TABLE tasks,task_relations,assets,task_asset_links,task_scope,exploration_nodes,exploration_anchors,activity,findings,finding_traffic_bindings,traffic_evidence_snapshots,http_repeater_runs,task_resources IN SHARE MODE`); e != nil {
			return e
		}
		p := TrafficProtection{IDs: map[string]bool{}, Hosts: map[string]bool{}}
		var databaseNow int64
		if e := tx.QueryRowContext(ctx, `SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()))::bigint`).Scan(&databaseNow); e != nil {
			return e
		}
		skew := databaseNow - time.Now().Unix()
		if skew < 0 {
			skew = -skew
		}
		if skew > 60 {
			return fmt.Errorf("记录与数据库时钟相差%d秒，未执行自动清理", skew)
		}
		margin := skew + 2
		rows, e := tx.QueryContext(ctx, `WITH RECURSIVE protected(id) AS (
SELECT t.id FROM tasks t WHERE t.deleted_at IS NULL AND t.archived_at IS NULL AND (
 t.paused OR t.queued OR t.status NOT IN ('done','failed','timeout') OR EXISTS(SELECT 1 FROM findings f WHERE f.task_id=t.id AND f.status IN ('pending','in_progress')) OR EXISTS (
 SELECT 1 FROM exploration_nodes n WHERE n.exploration_id=t.exploration_id AND n.state NOT IN ('dismissed','deleted','done','consumed')
 AND (n.kind='hint' OR n.payload->'verification'->>'state' IN ('not_tested','blocked','inconclusive'))))
UNION SELECT r.source_task_id FROM task_relations r JOIN protected p ON p.id=r.task_id)
SELECT t.id,t.exploration_id,FLOOR(EXTRACT(EPOCH FROM t.created_at))::bigint FROM tasks t JOIN protected p ON p.id=t.id`)
		if e != nil {
			return e
		}
		type task struct{ id, exp, created int64 }
		var tasks []task
		for rows.Next() {
			var t task
			if e = rows.Scan(&t.id, &t.exp, &t.created); e != nil {
				rows.Close()
				return e
			}
			tasks = append(tasks, t)
			if t.created <= margin {
				p.All = true
			} else if p.CaptureSince == 0 || t.created-margin < p.CaptureSince {
				p.CaptureSince = t.created - margin
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		p.Tasks = len(tasks)
		for _, t := range tasks {
			scopes, e := tx.QueryContext(ctx, `SELECT kind,COALESCE(domain,''),COALESCE(net::text,'') FROM task_scope WHERE task_id=$1`, t.id)
			if e != nil {
				return e
			}
			for scopes.Next() {
				var kind, domain, network string
				if e = scopes.Scan(&kind, &domain, &network); e != nil {
					scopes.Close()
					return e
				}
				switch kind {
				case "root_domain":
					if domain != "" {
						p.Domains = append(p.Domains, strings.ToLower(strings.TrimPrefix(domain, "*.")))
					}
				case "subdomain":
					if domain != "" {
						p.Hosts[strings.ToLower(domain)] = true
					}
				case "ip", "cidr":
					if prefix, err := netip.ParsePrefix(network); err == nil {
						p.Networks = append(p.Networks, prefix)
					} else {
						p.All = true
					}
				case "icp", "keyword":
					p.All = true
				}
			}
			e = scopes.Err()
			scopes.Close()
			if e != nil {
				return e
			}
			assets, e := tx.QueryContext(ctx, `SELECT COALESCE(domain,''),COALESCE(ip,''),COALESCE(url,'') FROM assets WHERE id IN (`+archiveAssetIDsQuery()+`) OR company_id IN (SELECT company_id FROM task_scope WHERE task_id=$1 AND kind='company')`, t.id, t.exp)
			if e != nil {
				return e
			}
			for assets.Next() {
				var domain, ip, raw string
				if e = assets.Scan(&domain, &ip, &raw); e != nil {
					assets.Close()
					return e
				}
				for _, host := range []string{domain, ip} {
					if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
						p.Hosts[host] = true
					}
				}
				if u, e := url.Parse(raw); e == nil && u.Hostname() != "" {
					p.Hosts[strings.ToLower(u.Hostname())] = true
				}
			}
			e = assets.Err()
			assets.Close()
			if e != nil {
				return e
			}
		}
		// Only structured, saved references are interpreted; never regex-match
		// arbitrary output text, domain substrings, or a nearby capture timestamp.
		refs, e := tx.QueryContext(ctx, `SELECT s.source_traffic_id FROM traffic_evidence_snapshots s WHERE EXISTS(SELECT 1 FROM finding_traffic_bindings b WHERE b.snapshot_id=s.id)
UNION SELECT v #>> '{}' FROM exploration_nodes n CROSS JOIN LATERAL jsonb_path_query(n.payload,'$.**.traffic_id') v
UNION SELECT v #>> '{}' FROM exploration_nodes n CROSS JOIN LATERAL jsonb_path_query(n.payload,'$.**.source_traffic_id') v
UNION SELECT v #>> '{}' FROM activity a CROSS JOIN LATERAL jsonb_path_query(COALESCE(a.metadata,'{}'::jsonb),'$.**.traffic_id') v
UNION SELECT v #>> '{}' FROM task_resources r CROSS JOIN LATERAL jsonb_path_query(to_jsonb(r),'$.**.traffic_id') v
UNION SELECT traffic_id FROM http_repeater_runs WHERE traffic_id IS NOT NULL
UNION SELECT source_traffic_id FROM http_repeater_runs WHERE source_traffic_id<>''`)
		if e != nil {
			return e
		}
		for refs.Next() {
			var id sql.NullString
			if e = refs.Scan(&id); e != nil {
				refs.Close()
				return e
			}
			if id.Valid && strings.TrimSpace(id.String) != "" {
				p.IDs[id.String] = true
			}
		}
		e = refs.Err()
		refs.Close()
		if e != nil {
			return e
		}
		return fn(p)
	})
}

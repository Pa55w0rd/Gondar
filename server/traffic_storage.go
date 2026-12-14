package server

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"gondar/db"
	"gondar/traffic"
)

const settingTrafficStorage = "traffic_storage"

func (m *Manager) readTrafficStoragePolicy() (traffic.StoragePolicy, error) {
	p := traffic.DefaultStoragePolicy()
	if m.pg == nil {
		return p, nil
	}
	raw, ok, err := m.pg.GetSetting(settingTrafficStorage)
	if err != nil {
		return p, err
	}
	if !ok || raw == "" {
		return p, nil
	}
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return p, fmt.Errorf("流量存储策略无效，录制已停止: %w", err)
	}
	return p, p.Validate()
}
func (m *Manager) TrafficStoragePolicy() traffic.StoragePolicy {
	p, _ := m.readTrafficStoragePolicy()
	return p
}
func (m *Manager) SetTrafficStoragePolicy(p traffic.StoragePolicy) error {
	if e := p.Validate(); e != nil {
		return e
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	persist := func() error { return m.pg.SetSetting(settingTrafficStorage, string(raw)) }
	if m.traffic != nil {
		return m.traffic.UpdateStoragePolicy(p, persist)
	}
	return persist()
}
func (m *Manager) configureTrafficStorage() {
	p, _ := m.readTrafficStoragePolicy()
	m.traffic.ConfigureStorage(p, func(ctx context.Context, apply func(db.TrafficProtection) error) error {
		if _, e := m.readTrafficStoragePolicy(); e != nil {
			return e
		}
		return m.pg.WithTrafficProtection(ctx, apply)
	}, func() (int64, error) { return traffic.DiskUsage(filepath.Join(m.dir, "evidence")) })
	ctx, cancel := context.WithTimeout(m.backgroundCtx, 5*time.Second)
	_ = m.traffic.MaintainStorage(ctx, time.Now())
	cancel()
	m.backgroundWG.Add(1)
	go func() { defer m.backgroundWG.Done(); m.traffic.RunStorage(m.backgroundCtx) }()
}

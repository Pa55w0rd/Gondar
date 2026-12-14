package db

// The passive delivery shape adapts AntiFox's Reproduction/ReproStep contract
// (AGPL-3.0), deef065c4bff34c564e560ab3a7553316e91a5ab, report/build.go.
// It describes saved material; it never schedules, executes or replays a step.
import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type FindingDeliveryDetails struct {
	SchemaVersion int                   `json:"schema_version"`
	Source        string                `json:"source,omitempty"`
	EntryPoint    string                `json:"entry_point"`
	Prerequisites []string              `json:"prerequisites"`
	Steps         []FindingDeliveryStep `json:"steps"`
	Provenance    string                `json:"provenance"`
}

type FindingDeliveryStep struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Request     string   `json:"request"`
	Response    string   `json:"response"`
	Expected    string   `json:"expected"`
	Observation string   `json:"observation"`
	Proves      string   `json:"proves"`
	BindingIDs  []string `json:"binding_ids"`
	ArtifactIDs []string `json:"artifact_ids"`
}

type FindingDelivery struct {
	FindingID          int64                   `json:"finding_id,string"`
	Version            int64                   `json:"version"`
	Details            *FindingDeliveryDetails `json:"details"`
	MissingBindingIDs  []string                `json:"missing_binding_ids"`
	MissingArtifactIDs []string                `json:"missing_artifact_ids"`
	Changed            bool                    `json:"changed,omitempty"`
}

func normalizeFindingDelivery(in *FindingDeliveryDetails) (*FindingDeliveryDetails, error) {
	if in == nil {
		return nil, nil
	}
	if in.SchemaVersion != 0 && in.SchemaVersion != 1 {
		return nil, fmt.Errorf("不支持的交付结构版本")
	}
	if len(in.Steps) > 64 || len(in.Prerequisites) > 32 {
		return nil, fmt.Errorf("交付记录最多64步、32项前提")
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out FindingDeliveryDetails
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	out.SchemaVersion = 1
	check := func(text string, max int) error {
		if len(text) > max {
			return fmt.Errorf("交付字段过长，请引用已保存原件而非粘贴全部正文")
		}
		return nil
	}
	out.EntryPoint = strings.TrimSpace(out.EntryPoint)
	out.Provenance = strings.TrimSpace(out.Provenance)
	if err := check(out.EntryPoint, 2048); err != nil {
		return nil, err
	}
	if err := check(out.Provenance, 4096); err != nil {
		return nil, err
	}
	for i, p := range out.Prerequisites {
		out.Prerequisites[i] = strings.TrimSpace(p)
		if out.Prerequisites[i] == "" {
			return nil, fmt.Errorf("前提说明不能为空")
		}
		if err := check(p, 2048); err != nil {
			return nil, err
		}
	}
	for i := range out.Steps {
		s := &out.Steps[i]
		if len(s.BindingIDs) > 16 || len(s.ArtifactIDs) > 16 {
			return nil, fmt.Errorf("单步最多引用16项已绑定证据")
		}
		if err := check(s.Title, 512); err != nil {
			return nil, err
		}
		for _, v := range []string{s.Description, s.Expected, s.Observation, s.Proves} {
			if err := check(v, 8192); err != nil {
				return nil, err
			}
		}
		// Keep entered request/response fragments verbatim. Authoritative bytes
		// remain in the immutable binding snapshot, not these editable notes.
		for _, v := range []string{s.Request, s.Response} {
			if err := check(v, 32768); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(s.Title+s.Description+s.Request+s.Response+s.Expected+s.Observation+s.Proves) == "" && len(s.BindingIDs) == 0 && len(s.ArtifactIDs) == 0 {
			return nil, fmt.Errorf("第%d步没有内容或证据引用", i+1)
		}
		for _, target := range []*[]string{&s.BindingIDs, &s.ArtifactIDs} {
			seen := map[string]bool{}
			ids := []string{}
			for _, id := range *target {
				n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
				if err != nil || n <= 0 {
					return nil, fmt.Errorf("第%d步的证据绑定编号无效", i+1)
				}
				key := strconv.FormatInt(n, 10)
				if !seen[key] {
					ids = append(ids, key)
					seen[key] = true
				}
			}
			*target = ids
		}
	}
	if out.Source != "" && out.Source != "manual" && out.Source != "recorded_evidence" {
		return nil, fmt.Errorf("交付材料来源无效")
	}
	if out.Source == "" && out.EntryPoint == "" && out.Provenance == "" && len(out.Prerequisites) == 0 && len(out.Steps) == 0 {
		return nil, nil
	}
	if out.Prerequisites == nil {
		out.Prerequisites = []string{}
	}
	if out.Steps == nil {
		out.Steps = []FindingDeliveryStep{}
	}
	return &out, nil
}

func ParseFindingDeliveryDetails(raw []byte) (*FindingDeliveryDetails, error) {
	var out *FindingDeliveryDetails
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("交付结构无法解析：%w", err)
	}
	return normalizeFindingDelivery(out)
}

func deliveryJSON(details *FindingDeliveryDetails) []byte {
	if details == nil {
		return []byte(`{}`)
	}
	raw, _ := json.Marshal(details)
	return raw
}

func deliveryMissing(details *FindingDeliveryDetails, bindings []FindingTrafficBinding) []string {
	missing := []string{}
	if details == nil {
		return missing
	}
	have := map[string]bool{}
	for _, b := range bindings {
		have[strconv.FormatInt(b.ID, 10)] = true
	}
	seen := map[string]bool{}
	for _, s := range details.Steps {
		for _, id := range s.BindingIDs {
			if !have[id] && !seen[id] {
				missing = append(missing, id)
				seen[id] = true
			}
		}
	}
	return missing
}

func findingDeliveryTx(tx *sql.Tx, id int64) (*FindingDelivery, error) {
	var raw []byte
	out := &FindingDelivery{FindingID: id}
	if err := tx.QueryRow(`SELECT delivery_details,evidence_version FROM findings WHERE id=$1`, id).Scan(&raw, &out.Version); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrFindingNotFound
		}
		return nil, err
	}
	var err error
	out.Details, err = ParseFindingDeliveryDetails(raw)
	if err != nil {
		return nil, err
	}
	traffic, err := FindingTrafficTx(tx, id)
	if err != nil {
		return nil, err
	}
	if out.Details == nil || out.Details.Source == "recorded_evidence" {
		f, err := GetFindingForExportTx(tx, id)
		if err != nil {
			return nil, err
		}
		if err = ProjectFindingDeliveryTx(tx, f); err != nil {
			return nil, err
		}
		out.Details = f.DeliveryDetails
	}
	out.MissingBindingIDs = deliveryMissing(out.Details, traffic.Bindings)
	out.MissingArtifactIDs, err = deliveryMissingArtifacts(tx, id, out.Details)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) GetFindingDelivery(ctx context.Context, id int64) (out *FindingDelivery, err error) {
	err = d.WithEvidenceTx(ctx, func(tx *sql.Tx) error { var e error; out, e = findingDeliveryTx(tx, id); return e })
	return
}

// SaveFindingDelivery is a manual report-edit transaction. It changes evidence
// version, but deliberately emits no exploration-progress notification.
func (d *DB) SaveFindingDelivery(ctx context.Context, id, version int64, input *FindingDeliveryDetails) (out *FindingDelivery, err error) {
	// An explicit edit (including clearing all fields) takes ownership. Automatic
	// projections must never overwrite it or re-create a deliberately cleared card.
	if input == nil {
		input = &FindingDeliveryDetails{}
	} else {
		copy := *input
		input = &copy
	}
	input.Source = "manual"
	normalized, err := normalizeFindingDelivery(input)
	if err != nil {
		return nil, err
	}
	if version < 0 {
		return nil, fmt.Errorf("证据版本不能为负数")
	}
	err = d.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		if err := LockFindingEvidenceTx(tx, id, &version); err != nil {
			return err
		}
		current, err := findingDeliveryTx(tx, id)
		if err != nil {
			return err
		}
		if string(deliveryJSON(current.Details)) == string(deliveryJSON(normalized)) {
			out = current
			return nil
		}
		traffic, err := FindingTrafficTx(tx, id)
		if err != nil {
			return err
		}
		if missing := deliveryMissing(normalized, traffic.Bindings); len(missing) > 0 {
			return fmt.Errorf("步骤引用必须属于本发现且仍然存在：%s", strings.Join(missing, ","))
		}
		missingArtifacts, err := deliveryMissingArtifacts(tx, id, normalized)
		if err != nil {
			return err
		}
		if len(missingArtifacts) > 0 {
			return fmt.Errorf("步骤截图必须仍归属本发现：%s", strings.Join(missingArtifacts, ","))
		}
		if _, err := tx.Exec(`UPDATE findings SET delivery_details=$2::jsonb WHERE id=$1`, id, deliveryJSON(normalized)); err != nil {
			return err
		}
		if err := bumpEvidenceVersionTx(tx, id); err != nil {
			return err
		}
		out = &FindingDelivery{FindingID: id, Version: version + 1, Details: normalized, MissingBindingIDs: []string{}, MissingArtifactIDs: []string{}, Changed: true}
		return nil
	})
	return
}

// Artifact IDs survive task archive/restore. Match both task and finding; a
// step number, path or same-task image is not an ownership claim.
func deliveryMissingArtifacts(tx *sql.Tx, findingID int64, details *FindingDeliveryDetails) ([]string, error) {
	missing := []string{}
	if details == nil {
		return missing, nil
	}
	seen := map[string]bool{}
	requested := []string{}
	for _, step := range details.Steps {
		for _, id := range step.ArtifactIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			requested = append(requested, id)
		}
	}
	if len(requested) == 0 {
		return missing, nil
	}
	rows, err := tx.Query(`SELECT a.id::text FROM task_artifacts a JOIN findings f ON f.task_id::text=a.task_id AND f.id=a.finding_id WHERE f.id=$1 AND a.kind='image'`, findingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		have[id] = true
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range requested {
		if !have[id] {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

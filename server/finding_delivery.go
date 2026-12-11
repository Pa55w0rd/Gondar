package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"gondar/db"
)

type deliveryArtifact struct {
	ID        string `json:"id"`
	TaskID    string `json:"task_id"`
	Name      string `json:"name"`
	Note      string `json:"note"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

func (s *Server) registerFindingDelivery(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/exploration/findings/{id}/delivery", s.findingDelivery)
	mux.HandleFunc("PUT /api/exploration/findings/{id}/delivery", s.findingDelivery)
}

func (s *Server) findingDelivery(w http.ResponseWriter, r *http.Request) {
	id, ok := s.findingTrafficAccess(w, r, r.Method == http.MethodPut)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		out, err := s.m.pg.GetFindingDelivery(r.Context(), id)
		if err != nil {
			evidenceError(w, err)
			return
		}
		artifacts := []deliveryArtifact{}
		f, err := s.m.pg.GetFinding(id)
		if err != nil {
			evidenceError(w, err)
			return
		}
		if f != nil && f.TaskID != nil {
			all, err := s.m.pg.ListTaskArtifacts(strconv.FormatInt(*f.TaskID, 10))
			if err != nil {
				evidenceError(w, err)
				return
			}
			for _, a := range all {
				if a.FindingID == id && a.Kind == "image" {
					artifacts = append(artifacts, deliveryArtifact{ID: strconv.FormatInt(a.ID, 10), TaskID: a.TaskID, Name: a.Name, Note: a.Note, SHA256: a.SHA256, SizeBytes: a.SizeBytes})
				}
			}
		}
		writeJSON(w, 200, struct {
			*db.FindingDelivery
			Artifacts []deliveryArtifact `json:"artifacts"`
		}{out, artifacts})
		return
	}
	var body struct {
		Version *int64                     `json:"version"`
		Details *db.FindingDeliveryDetails `json:"details"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeErr(w, 400, "交付记录格式错误："+err.Error())
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeErr(w, 400, "交付记录只能包含一个JSON对象")
		return
	}
	if body.Version == nil {
		writeErr(w, 400, "必须提供当前证据版本version")
		return
	}
	out, err := s.m.pg.SaveFindingDelivery(r.Context(), id, *body.Version, body.Details)
	if err != nil {
		evidenceError(w, err)
		return
	}
	writeJSON(w, 200, out)
}

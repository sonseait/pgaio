package handler

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"

	"pgaio/model"
	"pgaio/service"
)

type BackupHandler struct {
	walg *service.WalG
}

func (h *BackupHandler) VerifyBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BackupName string `json:"backupName"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}

	resp, err := h.walg.VerifyBackup(r.Context(), strings.TrimSpace(req.BackupName))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, model.APIResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, model.APIResponse{Success: true, Data: resp})
}

func NewBackupHandler(walg *service.WalG) *BackupHandler {
	return &BackupHandler{walg: walg}
}

// ListBackups returns the list of WAL-G backups.
func (h *BackupHandler) ListBackups(w http.ResponseWriter, r *http.Request) {
	backups, err := h.walg.ListBackups(r.Context(), r.URL.Query().Get("summary") != "1")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, model.APIResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, model.APIResponse{Success: true, Data: backups})
}

var backupSizeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,199}$`)

func (h *BackupHandler) BackupSize(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !backupSizeName.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, model.APIResponse{Error: "invalid backup name"})
		return
	}
	size, err := h.walg.BackupSize(r.Context(), name)
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("[walg] unable to read size for backup %q: %v", name, err)
			writeJSON(w, http.StatusBadGateway, model.APIResponse{Error: "backup size unavailable"})
		}
		return
	}
	writeJSON(w, http.StatusOK, model.APIResponse{Success: true, Data: map[string]int64{"compressed_size": size}})
}

// TriggerBackup starts a manual WAL-G backup.
func (h *BackupHandler) TriggerBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeJSON(w, http.StatusBadRequest, model.APIResponse{Error: "invalid request body"})
			return
		}
	}
	var resp *model.BackupTriggerResponse
	var err error
	switch req.Kind {
	case "full":
		resp, err = h.walg.TriggerFullBackup(r.Context())
	case "", "incremental":
		resp, err = h.walg.TriggerBackup(r.Context())
	default:
		writeJSON(w, http.StatusBadRequest, model.APIResponse{Error: "kind must be full or incremental"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, model.APIResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, model.APIResponse{Success: true, Data: resp})
}

// RestoreBackup handles restore requests.
func (h *BackupHandler) RestoreBackup(w http.ResponseWriter, r *http.Request) {
	var req model.RestoreRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, model.APIResponse{Error: "invalid request body"})
		return
	}

	resp, err := h.walg.RestoreBackup(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, model.APIResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, model.APIResponse{Success: true, Data: resp})
}

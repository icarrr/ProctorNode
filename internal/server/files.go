package server

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/filetransfer"
	"github.com/icarrr/proctornode/internal/protocol"
)

func (s *Server) filesError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, filetransfer.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, filetransfer.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, filetransfer.ErrBadName), errors.Is(err, filetransfer.ErrBadDestDir):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.storeError(w, err)
	}
}

// handleUploadFile stores the raw request body: POST /api/files?name=exam.pdf
// with Content-Type application/octet-stream (streamed, never buffered).
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context()).Username
	f, err := s.Files.Upload(r.Context(), r.URL.Query().Get("name"), r.Body, user)
	if err != nil {
		s.filesError(w, err)
		return
	}
	s.Audit.Record(r.Context(), user, audit.ActionUploadFile, f.Name, fmt.Sprintf("%d bytes sha256=%s", f.Size, f.SHA256[:12]), "")
	s.browsers.broadcast("files.changed", nil)
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	list, err := s.Files.ListFiles(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid file id")
		return
	}
	f, err := s.Files.DeleteFile(r.Context(), id)
	if err != nil {
		s.filesError(w, err)
		return
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionDeleteFile, f.Name, "", "")
	s.browsers.broadcast("files.changed", nil)
	w.WriteHeader(http.StatusNoContent)
}

type transferRequest struct {
	FileID    int64    `json:"file_id"`
	DeviceIDs []string `json:"device_ids"`
	RoomID    *int64   `json:"room_id"`
	DestDir   string   `json:"dest_dir"`
}

type transferResponse struct {
	Transfer filetransfer.Transfer `json:"transfer"`
	Skipped  []ActionResult        `json:"skipped"`
}

// handleCreateTransfer sends a library file to devices or a room. Offline
// devices are queued and receive the file when they reconnect.
func (s *Server) handleCreateTransfer(w http.ResponseWriter, r *http.Request) {
	var req transferRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if (len(req.DeviceIDs) == 0) == (req.RoomID == nil) {
		writeError(w, http.StatusBadRequest, "give either device_ids or room_id")
		return
	}
	req.DestDir = strings.TrimSpace(req.DestDir)
	if !filetransfer.ValidDestDir(req.DestDir) {
		writeError(w, http.StatusBadRequest, filetransfer.ErrBadDestDir.Error())
		return
	}
	f, err := s.Files.GetFile(r.Context(), req.FileID)
	if err != nil {
		s.filesError(w, err)
		return
	}
	targets, skipped, err := s.resolveTargets(r.Context(), req.DeviceIDs, req.RoomID)
	if err != nil {
		s.storeError(w, err)
		return
	}

	var ids []string
	for _, d := range targets {
		switch {
		case !d.Approved:
			skipped = append(skipped, ActionResult{DeviceID: d.ID, Name: d.Name, Status: StatusNotApproved})
		case s.Registry.IsOnline(d.ID) && !d.Capabilities.FileTransfer:
			skipped = append(skipped, ActionResult{DeviceID: d.ID, Name: d.Name, Status: StatusUnsupported})
		default:
			ids = append(ids, d.ID) // offline devices are queued
		}
	}
	if len(ids) == 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "no device can receive this file", "skipped": skipped})
		return
	}

	user := userFrom(r.Context()).Username
	t, err := s.Files.CreateTransfer(r.Context(), f.ID, ids, req.DestDir, user)
	if err != nil {
		s.filesError(w, err)
		return
	}

	detail := fmt.Sprintf("%d devices", len(ids))
	if req.RoomID != nil {
		if room, err := s.Devices.GetRoom(r.Context(), *req.RoomID); err == nil {
			detail = room.Name + ", " + detail
		}
	}
	if req.DestDir != "" {
		detail += ", dest=" + req.DestDir
	}
	s.Audit.Record(r.Context(), user, audit.ActionSendFile, f.Name, detail, "")

	for _, id := range ids {
		s.dispatchFetch(id, t.ID)
	}
	s.browsers.broadcast("transfers.changed", nil)
	writeJSON(w, http.StatusCreated, transferResponse{Transfer: t, Skipped: skipped})
}

func (s *Server) handleListTransfers(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.Files.ListTransfers(r.Context(), r.URL.Query().Get("device_id"), limit)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// handleRetryTransfer re-queues failed targets and sends them again.
func (s *Server) handleRetryTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid transfer id")
		return
	}
	t, err := s.Files.GetTransfer(r.Context(), id)
	if err != nil {
		s.filesError(w, err)
		return
	}
	ids, err := s.Files.Retry(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	for _, d := range ids {
		s.dispatchFetch(d, id)
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionSendFile, t.File.Name,
		fmt.Sprintf("retry, %d devices", len(ids)), "")
	s.browsers.broadcast("transfers.changed", nil)
	writeJSON(w, http.StatusOK, map[string]int{"retried": len(ids)})
}

// dispatchFetch tells an online agent to start (or resume) a transfer. It is
// asynchronous; offline agents simply stay queued.
func (s *Server) dispatchFetch(deviceID string, transferID int64) {
	if !s.Registry.IsOnline(deviceID) {
		return
	}
	go func() {
		ctx := contextBG()
		job, err := s.Files.Job(ctx, transferID, deviceID)
		if err != nil {
			return
		}
		res, err := s.agents.request(ctx, deviceID, protocol.ActionFileFetch, job, commandTimeout)
		switch {
		case err != nil:
			// Not delivered; stays queued and is resent on reconnect.
		case res.OK:
			if s.Files.MarkSent(ctx, transferID, deviceID) == nil {
				s.pushTransferTarget(transferID, deviceID, protocol.TransferSent, 0, "")
			}
		default:
			s.Files.UpdateTarget(ctx, transferID, deviceID, protocol.TransferFailed, 0, res.Error)
			s.pushTransferTarget(transferID, deviceID, protocol.TransferFailed, 0, res.Error)
		}
	}()
}

// resendPending re-dispatches every unfinished transfer to a device that just connected.
func (s *Server) resendPending(deviceID string) {
	jobs, err := s.Files.Pending(contextBG(), deviceID)
	if err != nil {
		s.Log.Error("load pending transfers", "device", deviceID, "err", err)
		return
	}
	for _, j := range jobs {
		s.dispatchFetch(deviceID, j.TransferID)
	}
}

// handleFileProgress stores a progress event from an agent.
func (s *Server) handleFileProgress(deviceID string, p protocol.FileProgress) {
	switch p.Status {
	case protocol.TransferDownloading, protocol.TransferDone, protocol.TransferFailed:
	default:
		return
	}
	if err := s.Files.UpdateTarget(contextBG(), p.TransferID, deviceID, p.Status, p.Bytes, p.Error); err != nil {
		return // not a target, or already done
	}
	s.pushTransferTarget(p.TransferID, deviceID, p.Status, p.Bytes, p.Error)
}

func (s *Server) pushTransferTarget(transferID int64, deviceID, status string, bytes int64, errMsg string) {
	s.browsers.broadcast("transfer.update", map[string]any{
		"transfer_id": transferID, "device_id": deviceID, "status": status, "bytes": bytes, "error": errMsg,
	})
}

// wsAuthPrefix marks the WebSocket subprotocol entry that carries device
// credentials for browser-based agents (ChromeOS), which cannot set headers:
// Sec-WebSocket-Protocol: proctornode, pn-auth.<base64url(device_id:token)>
const wsAuthPrefix = "pn-auth."

// agentFromRequest authenticates "Authorization: Bearer <device_id>:<token>",
// or the pn-auth subprotocol entry.
func (s *Server) agentFromRequest(r *http.Request) (device.Device, bool) {
	cred := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if cred == "" {
		for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
			if b64, ok := strings.CutPrefix(strings.TrimSpace(p), wsAuthPrefix); ok {
				if raw, err := base64.RawURLEncoding.DecodeString(b64); err == nil {
					cred = string(raw)
				}
			}
		}
	}
	id, token, ok := strings.Cut(cred, ":")
	if !ok {
		return device.Device{}, false
	}
	d, err := s.Devices.Authenticate(r.Context(), id, token)
	return d, err == nil
}

// handleAgentTransferContent serves a transfer's file to one of its target
// devices, with Range support so interrupted downloads resume.
func (s *Server) handleAgentTransferContent(w http.ResponseWriter, r *http.Request) {
	d, ok := s.agentFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid device credentials")
		return
	}
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid transfer id")
		return
	}
	f, err := s.Files.FileForTarget(r.Context(), id, d.ID)
	if errors.Is(err, filetransfer.ErrNotTarget) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		s.filesError(w, err)
		return
	}
	content, err := s.Files.Open(f)
	if err != nil {
		s.Log.Error("open stored file", "file", f.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "file content missing")
		return
	}
	defer content.Close()
	w.Header().Set("X-Content-SHA256", f.SHA256)
	http.ServeContent(w, r, f.Name, time.Unix(f.CreatedAt, 0), content)
}

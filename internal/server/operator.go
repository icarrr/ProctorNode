package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/tlspin"
)

// Session ---------------------------------------------------------------------

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ip := s.clientIP(r)
	if ok, wait := s.throttle.Allowed(ip); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("too many failed logins; try again in %d minutes", int(wait.Minutes())+1))
		return
	}
	token, u, err := s.Auth.Login(r.Context(), req.Username, req.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		s.Audit.Record(r.Context(), req.Username, audit.ActionLoginFailed, req.Username, "ip="+ip, audit.ResultFailure)
		if s.throttle.Fail(ip) {
			s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionLoginThrottled, ip, "5 failed logins; locked for 5 minutes", audit.ResultFailure)
		}
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if err != nil {
		s.storeError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(auth.SessionTTL.Seconds()),
	})
	s.throttle.Success(ip)
	s.Audit.Record(r.Context(), u.Username, audit.ActionLogin, u.Username, "ip="+ip, "")
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if u, err := s.Auth.SessionUser(r.Context(), c.Value); err == nil {
			s.Audit.Record(r.Context(), u.Username, audit.ActionLogout, u.Username, "", "")
		}
		s.Auth.Logout(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, userFrom(r.Context()))
}

func (s *Server) handleServerInfo(w http.ResponseWriter, r *http.Request) {
	info := s.info()
	info.AgentPlatforms = s.installPlatforms()
	if u := s.Info.PublicURL; s.isPublic(r) {
		// Seen through the tunnel: show the address and trust mode that work there.
		info.URLs, info.Fingerprint, info.SPKIPin = []string{u}, tlspin.PublicCA, ""
		c := BuildSetupCommands(u, "", "")
		if s.ExtensionFS != nil {
			c.Chromebook = u + "/chromebook"
		}
		info.Setup = &c
	} else if u := info.preferredURL(); u != "" {
		c := BuildSetupCommands(u, s.Info.Fingerprint, s.Info.SPKIPin)
		if s.ExtensionFS != nil {
			c.Chromebook = info.chromebookURL()
		}
		c.Windows7 = s.windows7SetupCommand(u)
		info.Setup = &c
	}
	writeJSON(w, http.StatusOK, info)
}

// Stop code -------------------------------------------------------------------

type stopCode struct {
	Code string `json:"code"`
}

func (s *Server) handleGetStopCode(w http.ResponseWriter, r *http.Request) {
	code, err := s.Devices.StopCode(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stopCode{code})
}

// handleSetStopCode changes the code for every device. Agents that are offline
// keep the old one until they connect again.
func (s *Server) handleSetStopCode(w http.ResponseWriter, r *http.Request) {
	var req stopCode
	if !decodeJSON(w, r, &req) {
		return
	}
	code, err := s.Devices.SetStopCode(r.Context(), req.Code)
	if err != nil {
		s.storeError(w, err)
		return
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionChangeStopCode, "all devices", "", "")
	list, err := s.Devices.List(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	for _, d := range list {
		if d.Approved && s.Registry.IsOnline(d.ID) {
			go s.sendWelcome(contextBG(), d) // one stuck PC must not delay the others
		}
	}
	writeJSON(w, http.StatusOK, stopCode{code})
}

// Devices ---------------------------------------------------------------------

func (s *Server) annotated(d device.Device) device.Device {
	s.Registry.Annotate(&d)
	d.UpdateAvailable = s.updateAvailable(d)
	return d
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	list, err := s.Devices.List(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	for i := range list {
		list[i] = s.annotated(list[i])
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	d, err := s.Devices.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.annotated(d))
}

type deviceUpdate struct {
	Name   string `json:"name"`
	RoomID *int64 `json:"room_id"`
}

func (s *Server) updateDevice(w http.ResponseWriter, r *http.Request, approve bool) {
	id := r.PathValue("id")
	var req deviceUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	user := userFrom(r.Context()).Username
	action := audit.ActionUpdateDevice
	if approve {
		action = audit.ActionApproveDevice
	}

	d, err := s.Devices.Update(r.Context(), id, req.Name, req.RoomID, approve)
	if err != nil {
		s.Audit.Record(r.Context(), user, action, id, err.Error(), audit.ResultFailure)
		s.storeError(w, err)
		return
	}
	detail := "room=none"
	if d.RoomID != nil {
		if room, err := s.Devices.GetRoom(r.Context(), *d.RoomID); err == nil {
			detail = "room=" + room.Name
		}
	}
	s.Audit.Record(r.Context(), user, action, d.Name, detail, "")
	s.sendWelcome(r.Context(), d) // agent shows its new name / approval state
	if d.LockDesired {
		s.pushLockState(d, d.Capabilities) // lock screen shows the new name
	}
	if d.Approved && s.Registry.IsOnline(d.ID) {
		s.pushExamPolicy(d) // the room, and so the exam, may have changed
	}
	s.pushDevice(d.ID)
	writeJSON(w, http.StatusOK, s.annotated(d))
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	s.updateDevice(w, r, false)
}
func (s *Server) handleApproveDevice(w http.ResponseWriter, r *http.Request) {
	s.updateDevice(w, r, true)
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	d, err := s.Devices.Get(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	if err := s.Devices.Delete(r.Context(), id); err != nil {
		s.storeError(w, err)
		return
	}
	s.agents.disconnect(id, "device removed")
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionRemoveDevice, d.Name, "", "")
	s.browsers.broadcast("device.removed", map[string]string{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

// handleBlockDevice removes a device and blocks its machine, so the agent
// cannot register again (enrollment is open, so a plain remove would let it
// come straight back as pending).
func (s *Server) handleBlockDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	user := userFrom(r.Context()).Username
	d, err := s.Devices.Block(r.Context(), id, user)
	if err != nil {
		s.storeError(w, err)
		return
	}
	s.agents.disconnect(id, "device removed")
	s.Audit.Record(r.Context(), user, audit.ActionBlockDevice, d.Name, "hostname="+d.Hostname+" ip="+d.IP, "")
	s.browsers.broadcast("device.removed", map[string]string{"id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListBlocked(w http.ResponseWriter, r *http.Request) {
	list, err := s.Devices.ListBlocked(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleUnblock(w http.ResponseWriter, r *http.Request) {
	b, err := s.Devices.Unblock(r.Context(), r.PathValue("machine_id"))
	if err != nil {
		s.storeError(w, err)
		return
	}
	target := b.Hostname
	if target == "" {
		target = b.MachineID
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionUnblockDevice, target, "machine_id="+b.MachineID, "")
	w.WriteHeader(http.StatusNoContent)
}

// pushDevice sends the current state of one device to every browser.
func (s *Server) pushDevice(id string) {
	d, err := s.Devices.Get(contextBG(), id)
	if errors.Is(err, device.ErrNotFound) {
		s.browsers.broadcast("device.removed", map[string]string{"id": id})
		return
	}
	if err != nil {
		s.Log.Error("load device for push", "id", id, "err", err)
		return
	}
	s.browsers.broadcast("device.update", s.annotated(d))
}

// Rooms -----------------------------------------------------------------------

func pathInt(r *http.Request, name string) (int64, error) {
	return strconv.ParseInt(r.PathValue(name), 10, 64)
}

func (s *Server) handleListRooms(w http.ResponseWriter, r *http.Request) {
	list, err := s.Devices.ListRooms(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	room, err := s.Devices.CreateRoom(r.Context(), req.Name)
	if err != nil {
		s.storeError(w, err)
		return
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionCreateRoom, room.Name, "", "")
	s.browsers.broadcast("rooms.changed", nil)
	writeJSON(w, http.StatusCreated, room)
}

func (s *Server) handleRenameRoom(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid room id")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	old, err := s.Devices.GetRoom(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	room, err := s.Devices.RenameRoom(r.Context(), id, req.Name)
	if err != nil {
		s.storeError(w, err)
		return
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionRenameRoom, room.Name, "from="+old.Name, "")
	s.browsers.broadcast("rooms.changed", nil)
	writeJSON(w, http.StatusOK, room)
}

func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid room id")
		return
	}
	room, err := s.Devices.GetRoom(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	if err := s.Devices.DeleteRoom(r.Context(), id); err != nil {
		s.storeError(w, err)
		return
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionDeleteRoom, room.Name,
		fmt.Sprintf("%d devices unassigned", room.DeviceCount), "")
	s.browsers.broadcast("rooms.changed", nil)
	s.browsers.broadcast("devices.reload", nil) // room_id changed on several devices
	w.WriteHeader(http.StatusNoContent)
}

// Audit -----------------------------------------------------------------------

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := audit.Filter{Actor: q.Get("actor"), Action: q.Get("action"), Query: q.Get("q")}
	f.BeforeID, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	list, err := s.Audit.List(r.Context(), f)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// Operators ---------------------------------------------------------------------

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.Auth.ListUsers(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"` // omitted: proctor, the least access
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role == "" {
		req.Role = auth.RoleProctor
	}
	u, err := s.Auth.CreateUser(r.Context(), req.Username, req.Password, req.Role)
	if errors.Is(err, auth.ErrUserExists) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionCreateUser, u.Username, "role "+u.Role, "")
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	me := userFrom(r.Context())
	if id == me.ID {
		writeError(w, http.StatusConflict, "you cannot delete your own account")
		return
	}
	u, err := s.Auth.DeleteUser(r.Context(), id)
	switch {
	case errors.Is(err, auth.ErrLastUser):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, auth.ErrLastAdmin):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, auth.ErrUserNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		s.storeError(w, err)
		return
	}
	s.Audit.Record(r.Context(), me.Username, audit.ActionDeleteUser, u.Username, "", "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) credentialsChanged() {
	if s.OnCredentialsChanged != nil {
		s.OnCredentialsChanged()
	}
}

// handleRenameUser renames any operator account, including your own and the
// first-run "admin" (handing it to a named person), and/or sets another
// operator's role. Sessions stay valid.
func (s *Server) handleRenameUser(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var req struct {
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	me := userFrom(r.Context())
	if req.Role != "" {
		if id == me.ID {
			writeError(w, http.StatusBadRequest, "you cannot change your own role")
			return
		}
		old, err := s.Auth.SetRole(r.Context(), id, req.Role)
		switch {
		case errors.Is(err, auth.ErrUserNotFound):
			writeError(w, http.StatusNotFound, err.Error())
			return
		case errors.Is(err, auth.ErrInvalidRole), errors.Is(err, auth.ErrLastAdmin):
			writeError(w, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			s.storeError(w, err)
			return
		}
		if old.Role != req.Role {
			s.Audit.Record(r.Context(), me.Username, audit.ActionSetRole, old.Username, "role "+old.Role+" → "+req.Role, "")
		}
		if req.Username == "" {
			writeJSON(w, http.StatusOK, auth.User{ID: id, Username: old.Username, Role: req.Role})
			return
		}
	}
	old, err := s.Auth.RenameUser(r.Context(), id, req.Username)
	switch {
	case errors.Is(err, auth.ErrUserExists):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, auth.ErrUserNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	u := auth.User{ID: id, Username: strings.TrimSpace(req.Username), Role: old.Role}
	s.Audit.Record(r.Context(), userFrom(r.Context()).Username, audit.ActionRenameUser, u.Username, "renamed from "+old.Username, "")
	s.credentialsChanged()
	writeJSON(w, http.StatusOK, u)
}

// handleResetPassword sets a new password for another operator (who forgot
// theirs) and signs them out everywhere. Your own password goes through
// /api/me/password, which asks for the current one.
func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	me := userFrom(r.Context())
	if id == me.ID {
		writeError(w, http.StatusConflict, "change your own password under Your password")
		return
	}
	u, err := s.Auth.SetPasswordByID(r.Context(), id, req.Password)
	switch {
	case errors.Is(err, auth.ErrUserNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Audit.Record(r.Context(), me.Username, audit.ActionResetPassword, u.Username, "", "")
	s.credentialsChanged()
	w.WriteHeader(http.StatusNoContent)
}

// handleChangePassword lets an operator change their own password; it needs
// the current one, and other sessions of that operator are ended.
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	me := userFrom(r.Context())
	if !s.Auth.CheckPassword(r.Context(), me.Username, req.Current) {
		s.Audit.Record(r.Context(), me.Username, audit.ActionChangePassword, me.Username, "wrong current password", audit.ResultFailure)
		writeError(w, http.StatusForbidden, "current password is wrong")
		return
	}
	if err := s.Auth.SetPassword(r.Context(), me.Username, req.New); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.Audit.Record(r.Context(), me.Username, audit.ActionChangePassword, me.Username, "", "")
	s.credentialsChanged()
	// SetPassword ended every session, including this one: issue a fresh one.
	token, _, err := s.Auth.Login(r.Context(), me.Username, req.New)
	if err == nil {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
			Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: int(auth.SessionTTL.Seconds())})
	}
	w.WriteHeader(http.StatusNoContent)
}

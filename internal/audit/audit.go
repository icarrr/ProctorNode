// Package audit records operator and system actions (PRD §23).
package audit

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"time"
)

// Actions. Keep names stable: they are shown in the UI and used in filters.
const (
	ActionLogin            = "LOGIN"
	ActionLoginFailed      = "LOGIN_FAILED"
	ActionLogout           = "LOGOUT"
	ActionDeviceRegistered = "DEVICE_REGISTERED"
	ActionApproveDevice    = "APPROVE_DEVICE"
	ActionUpdateDevice     = "UPDATE_DEVICE"
	ActionRemoveDevice     = "REMOVE_DEVICE"
	ActionCreateRoom       = "CREATE_ROOM"
	ActionRenameRoom       = "RENAME_ROOM"
	ActionDeleteRoom       = "DELETE_ROOM"
	ActionBlockDevice      = "BLOCK_DEVICE"
	ActionUnblockDevice    = "UNBLOCK_DEVICE"
	ActionInstallScript    = "INSTALL_SCRIPT_FETCHED"
	ActionCreateUser       = "CREATE_USER"
	ActionChangePassword   = "CHANGE_PASSWORD"
	ActionRenameUser       = "RENAME_USER"
	ActionResetPassword    = "RESET_PASSWORD"
	ActionChangeStopCode   = "CHANGE_STOP_CODE"
	ActionRestartDevice    = "RESTART_DEVICE"
	ActionShutdownDevice   = "SHUTDOWN_DEVICE"
	ActionUploadFile       = "UPLOAD_FILE"
	ActionDeleteFile       = "DELETE_FILE"
	ActionSendFile         = "SEND_FILE"
	ActionLockDevice       = "LOCK_DEVICE"
	ActionUnlockDevice     = "UNLOCK_DEVICE"
	ActionKeepAwakeOn      = "KEEP_AWAKE_ON"
	ActionKeepAwakeOff     = "KEEP_AWAKE_OFF"
	ActionSendMessage      = "SEND_MESSAGE"
	ActionUpdateAgent      = "UPDATE_AGENT"
	ActionAgentUpdateFail  = "AGENT_UPDATE_FAILED"
	ActionRemoteStart      = "REMOTE_SESSION_STARTED"
	ActionRemoteEnd        = "REMOTE_SESSION_ENDED"
	ActionExamCreated      = "EXAM_CREATED"
	ActionExamUpdated      = "EXAM_UPDATED"
	ActionExamDeleted      = "EXAM_DELETED"
	ActionAlertAck         = "ALERT_ACKNOWLEDGED"
	ActionDeleteUser       = "DELETE_USER"
	ActionLoginThrottled   = "LOGIN_THROTTLED"
)

// ExamAction names a lifecycle transition, e.g. EXAM_RUNNING.
func ExamAction(status string) string { return "EXAM_" + strings.ToUpper(status) }

const (
	ResultSuccess = "SUCCESS"
	ResultFailure = "FAILURE"
)

// ActorSystem marks entries not caused by an operator.
const ActorSystem = "system"

// Entry is one audit record.
type Entry struct {
	ID        int64  `json:"id"`
	CreatedAt int64  `json:"created_at"`
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	Target    string `json:"target"`
	Detail    string `json:"detail"`
	Result    string `json:"result"`
}

// Log writes audit entries.
type Log struct {
	DB  *sql.DB
	Now func() time.Time
}

func New(db *sql.DB) *Log { return &Log{DB: db, Now: time.Now} }

// Record writes an entry. Audit failures are logged, never returned: an audit
// write must not make the operator's action fail after it already happened.
func (l *Log) Record(ctx context.Context, actor, action, target, detail, result string) {
	if result == "" {
		result = ResultSuccess
	}
	_, err := l.DB.ExecContext(ctx,
		"INSERT INTO audit_log(created_at, actor, action, target, detail, result) VALUES (?, ?, ?, ?, ?, ?)",
		l.Now().Unix(), actor, action, target, detail, result)
	if err != nil {
		slog.Error("audit write failed", "action", action, "target", target, "err", err)
	}
}

// Filter narrows List results. Zero values mean "any".
type Filter struct {
	Actor    string
	Action   string
	Query    string // substring match on target or detail
	BeforeID int64  // pagination: entries with id < BeforeID
	Limit    int
}

// List returns entries newest first.
func (l *Log) List(ctx context.Context, f Filter) ([]Entry, error) {
	var where []string
	var args []any
	if f.Actor != "" {
		where = append(where, "actor = ?")
		args = append(args, f.Actor)
	}
	if f.Action != "" {
		where = append(where, "action = ?")
		args = append(args, f.Action)
	}
	if f.Query != "" {
		where = append(where, "(target LIKE ? OR detail LIKE ?)")
		q := "%" + f.Query + "%"
		args = append(args, q, q)
	}
	if f.BeforeID > 0 {
		where = append(where, "id < ?")
		args = append(args, f.BeforeID)
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	q := "SELECT id, created_at, actor, action, target, detail, result FROM audit_log"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, f.Limit)

	rows, err := l.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.Result); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

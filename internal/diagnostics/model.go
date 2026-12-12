package diagnostics

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	localOnly = "LOCAL_ONLY"
	active    = "ACTIVE"
	stopped   = "STOPPED"

	waiting       = "waiting"
	uploading     = "uploading"
	cancelled     = "cancelled"
	expired       = "expired"
	pending       = "pending"
	mappingMiss   = "mapping_missing"
	notRequired   = "not_required"
	deobfuscated  = "deobfuscated"
	retraceFailed = "failed"
)

var (
	identifier = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	kinds      = []string{"log", "event", "exception"}
	levels     = []string{"VERBOSE", "DEBUG", "INFO", "WARN", "ERROR", "ASSERT"}
)

type buildMeta struct {
	ApplicationID string `json:"applicationId"`
	BuildID       string `json:"buildId"`
	Variant       string `json:"variant"`
	VersionCode   int64  `json:"versionCode"`
	VersionName   string `json:"versionName"`
}

func (b buildMeta) valid() bool {
	return identifier.MatchString(b.ApplicationID) && identifier.MatchString(b.BuildID) &&
		identifier.MatchString(b.Variant) && b.VersionCode > 0 && len(b.VersionName) <= 128 &&
		b.VersionName != "" && asciiHeader(b.VersionName)
}

type interval struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (i interval) valid() bool {
	return validTime(i.From) && validTime(i.To) && i.From.Before(i.To)
}

func (i interval) within(other interval) bool {
	return !i.From.Before(other.From) && !i.To.After(other.To)
}

func (i interval) includes(t time.Time) bool {
	return !t.Before(i.From) && t.Before(i.To)
}

type policy struct {
	Mode             string     `json:"mode"`
	Revision         int64      `json:"revision"`
	ExpiresAt        *time.Time `json:"expiresAt"`
	Level            string     `json:"level"`
	BufferBytes      int64      `json:"bufferBytes"`
	RetentionSeconds int64      `json:"retentionSeconds"`
}

func (p policy) effective(now time.Time) string {
	if p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
		return stopped
	}
	return p.Mode
}

func (b buildMeta) forProject(projectID string) buildMeta {
	if projectID != "" {
		b.ApplicationID = projectBuildPrefix(projectID) + b.ApplicationID
	}
	return b
}

type installation struct {
	ProjectID        string          `json:"projectId,omitempty"`
	ID               string          `json:"installationId"`
	UserID           string          `json:"userId"`
	DeviceID         string          `json:"-"`
	Build            buildMeta       `json:"build"`
	Device           json.RawMessage `json:"device"`
	LastContact      time.Time       `json:"lastContact"`
	Policy           policy          `json:"policy"`
	AppliedRevision  int64           `json:"appliedRevision"`
	AppliedAt        *time.Time      `json:"appliedAt"`
	AppliedPolicy    *policy         `json:"appliedPolicy"`
	Buffer           *interval       `json:"buffer"`
	BufferReportedAt *time.Time      `json:"bufferReportedAt"`
}

type commandResult struct {
	Status string    `json:"status"`
	Range  *interval `json:"range"`
	Count  int64     `json:"count"`
	Reason string    `json:"reason,omitempty"`
}

type command struct {
	ID             string         `json:"commandId"`
	InstallationID string         `json:"installationId"`
	Range          interval       `json:"range"`
	ExpiresAt      time.Time      `json:"expiresAt"`
	Types          []string       `json:"types"`
	Status         string         `json:"status"`
	Source         string         `json:"source"`
	AcceptedCount  int64          `json:"acceptedCount"`
	CreatedAt      time.Time      `json:"createdAt"`
	UpdatedAt      time.Time      `json:"updatedAt"`
	Result         *commandResult `json:"result"`
}

type sessionInfo struct {
	ID        string          `json:"sessionId"`
	Kind      string          `json:"kind"`
	StartedAt time.Time       `json:"startedAt"`
	Device    json.RawMessage `json:"device,omitempty"`
}

type session struct {
	sessionInfo
	Build       buildMeta `json:"build"`
	FirstAt     time.Time `json:"firstAt"`
	LastAt      time.Time `json:"lastAt"`
	RecordCount int64     `json:"recordCount"`
}

type logData struct {
	Level   string `json:"level"`
	Tag     string `json:"tag"`
	Message string `json:"message"`
}

type eventData struct {
	Name          string          `json:"name"`
	SchemaVersion int64           `json:"schemaVersion"`
	OperationID   string          `json:"operationId,omitempty"`
	Fields        json.RawMessage `json:"fields"`
}

type exceptionData struct {
	Fields     json.RawMessage `json:"fields,omitempty"`
	Type       string          `json:"type"`
	Message    string          `json:"message"`
	Thread     string          `json:"thread"`
	Stack      string          `json:"stack"`
	Causes     []exceptionData `json:"causes,omitempty"`
	Suppressed []exceptionData `json:"suppressed,omitempty"`
	Device     json.RawMessage `json:"device"`
	StackKind  string          `json:"stackKind,omitempty"`
}

type record struct {
	ID             string         `json:"recordId"`
	InstallationID string         `json:"installationId"`
	Sequence       int64          `json:"sequence"`
	DeviceAt       time.Time      `json:"deviceAt"`
	Session        sessionInfo    `json:"session"`
	Build          buildMeta      `json:"build"`
	Type           string         `json:"type"`
	Log            *logData       `json:"log,omitempty"`
	Event          *eventData     `json:"event,omitempty"`
	Exception      *exceptionData `json:"exception,omitempty"`
}

type recordView struct {
	record
	ReceivedAt    time.Time `json:"receivedAt"`
	RetraceStatus string    `json:"retraceStatus"`
	RestoredStack *string   `json:"restoredStack,omitempty"`
	RetraceError  *string   `json:"retraceError,omitempty"`
}

type batch struct {
	ID            string   `json:"batchId"`
	UpperSequence int64    `json:"upperSequence"`
	Records       []record `json:"records"`
}

type receipt struct {
	BatchID           string    `json:"batchId"`
	CommandID         string    `json:"commandId"`
	AcceptedAt        time.Time `json:"acceptedAt"`
	AcceptedRecordIDs []string  `json:"acceptedRecordIds"`
}

func id() string {
	var value [16]byte
	rand.Read(value[:])
	return hex.EncodeToString(value[:])
}

func fingerprint(value []byte) string {
	digest := sha256.Sum256(value)
	return hex.EncodeToString(digest[:])
}

func encode(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func normalizeObject(raw *json.RawMessage, optional bool) bool {
	if (len(*raw) == 0 || string(*raw) == "null") && optional {
		*raw = nil
		return true
	}
	var data map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(*raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&data); err != nil || data == nil {
		return false
	}
	*raw = json.RawMessage(encode(data))
	return true
}

func asciiHeader(s string) bool {
	for _, c := range s {
		if c < 32 || c > 126 {
			return false
		}
	}
	return true
}

func validTime(t time.Time) bool {
	return t.Year() >= 1678 && t.Year() <= 2261
}

func instant(value int64) time.Time {
	return time.Unix(0, value).UTC()
}

func nullableInstant(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	result := instant(value.Int64)
	return &result
}

func normalizeInterval(value *interval) {
	value.From = value.From.UTC()
	value.To = value.To.UTC()
}

func containsText(value string, maxLen int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= maxLen && !strings.ContainsRune(value, 0)
}

func validTypes(types []string) bool {
	seen := map[string]bool{}
	for _, typ := range types {
		if !slices.Contains(kinds, typ) || seen[typ] {
			return false
		}
		seen[typ] = true
	}
	return len(seen) > 0
}

func validateRecord(r *record, installationID, applicationID string, upper int64) error {
	if r.InstallationID != installationID || r.Build.ApplicationID != applicationID {
		return fail(403, "binding_mismatch", "record belongs to another installation or application")
	}
	if !identifier.MatchString(r.ID) || r.Sequence < 1 || r.Sequence > upper || !validTime(r.DeviceAt) ||
		!identifier.MatchString(r.Session.ID) || !validTime(r.Session.StartedAt) ||
		!slices.Contains([]string{"foreground", "background", "safe_mode"}, r.Session.Kind) ||
		!r.Build.valid() || !normalizeObject(&r.Session.Device, true) {
		return fail(422, "invalid_record", "invalid record metadata")
	}
	r.DeviceAt = r.DeviceAt.UTC()
	r.Session.StartedAt = r.Session.StartedAt.UTC()
	switch r.Type {
	case "log":
		if r.Log != nil && r.Event == nil && r.Exception == nil &&
			slices.Contains(levels, r.Log.Level) && validIndexText(r.Log.Tag, 256) && validIndexText(r.Log.Message, 256*1024) {
			return nil
		}
	case "event":
		if r.Event != nil && r.Log == nil && r.Exception == nil &&
			containsText(r.Event.Name, 256) && r.Event.SchemaVersion > 0 &&
			(r.Event.OperationID == "" || identifier.MatchString(r.Event.OperationID)) && normalizeObject(&r.Event.Fields, false) {
			return nil
		}
	case "exception":
		if r.Exception != nil && r.Log == nil && r.Event == nil && normalizeException(r.Exception, 0) {
			return nil
		}
	}
	return fail(422, "invalid_record", fmt.Sprintf("invalid %s record payload", r.Type))
}

func validIndexText(value string, maxLen int) bool {
	return len(value) <= maxLen && !strings.ContainsRune(value, 0)
}

func normalizeException(e *exceptionData, depth int) bool {
	if depth > 12 || !containsText(e.Type, 512) || !validIndexText(e.Message, 256*1024) ||
		!normalizeObject(&e.Fields, true) || !normalizeObject(&e.Device, true) || !slices.Contains([]string{"", "jvm", "plain", "native"}, e.StackKind) {
		return false
	}
	if depth == 0 && (!containsText(e.Stack, 512*1024) || !containsText(e.Thread, 512)) {
		return false
	}
	for i := range e.Causes {
		if !normalizeException(&e.Causes[i], depth+1) {
			return false
		}
	}
	for i := range e.Suppressed {
		if !normalizeException(&e.Suppressed[i], depth+1) {
			return false
		}
	}
	return true
}

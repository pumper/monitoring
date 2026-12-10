package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"
)

// ReadTokens: YAML {tokens: [{name, sha256, scopes: [read, test_runs]}]}.
type ReadTokens struct {
	entries []readToken
}

type readToken struct {
	name   string
	hash   [32]byte
	scopes map[string]bool
}

// LoadReadTokens loads the API token file (mode 0600).
func LoadReadTokens(path string) (*ReadTokens, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o022 != 0 && os.Getenv("MONITORING_ALLOW_LOOSE_SECRET_PERMS") != "1" {
		return nil, fmt.Errorf("%s must not be group- or world-writable", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f struct {
		Tokens []struct {
			Name   string   `yaml:"name"`
			SHA256 string   `yaml:"sha256"`
			Scopes []string `yaml:"scopes"`
		} `yaml:"tokens"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	t := &ReadTokens{}
	for _, e := range f.Tokens {
		raw, err := hex.DecodeString(e.SHA256)
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("token %s: sha256 must be 64 hex chars", e.Name)
		}
		rt := readToken{name: e.Name, scopes: map[string]bool{}}
		copy(rt.hash[:], raw)
		for _, s := range e.Scopes {
			rt.scopes[s] = true
		}
		t.entries = append(t.entries, rt)
	}
	return t, nil
}

// NewStaticReadTokens for tests.
func NewStaticReadTokens(tok string, scopes ...string) *ReadTokens {
	rt := readToken{name: "test", hash: sha256.Sum256([]byte(tok)), scopes: map[string]bool{}}
	for _, s := range scopes {
		rt.scopes[s] = true
	}
	return &ReadTokens{entries: []readToken{rt}}
}

func (t *ReadTokens) check(r *http.Request, scope string) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	h := sha256.Sum256([]byte(tok))
	allowed := false
	for _, e := range t.entries {
		if subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1 && e.scopes[scope] {
			allowed = true
		}
	}
	return allowed
}

// Options for the API.
type Options struct {
	HomerURL       string
	HomerRetention time.Duration
	PrivacyMode    string // full | masked | hash (must match the processor)
	HashKeyFile    string
	MaskPrefix     int
	MaskSuffix     int
}

// API handlers.
type API struct {
	pool *pgxpool.Pool
	tok  *ReadTokens
	opt  Options
	log  *slog.Logger
	key  []byte
	now  func() time.Time
}

// New builds the API.
func New(pool *pgxpool.Pool, tok *ReadTokens, opt Options, log *slog.Logger) *API {
	a := &API{pool: pool, tok: tok, opt: opt, log: log, now: time.Now}
	if opt.MaskPrefix == 0 && opt.MaskSuffix == 0 {
		a.opt.MaskPrefix, a.opt.MaskSuffix = 4, 2
	}
	if opt.HashKeyFile != "" {
		a.key, _ = os.ReadFile(opt.HashKeyFile)
	}
	return a
}

// Register mounts routes.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/calls", a.auth("read", a.listCalls))
	mux.HandleFunc("GET /api/v1/calls/{call_id}", a.auth("read", a.getCall))
	mux.HandleFunc("POST /api/v1/test-runs", a.auth("test_runs", a.createTestRun))
	mux.HandleFunc("GET /api/v1/test-runs", a.auth("read", a.listTestRuns))
}

func (a *API) auth(scope string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.tok.check(r, scope) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// numberForm transforms a searched number like the processor stored it.
func (a *API) numberForm(n string) string {
	switch a.opt.PrivacyMode {
	case "masked":
		r := []rune(n)
		if len(r) <= a.opt.MaskPrefix+a.opt.MaskSuffix {
			return strings.Repeat("*", len(r))
		}
		return string(r[:a.opt.MaskPrefix]) + strings.Repeat("*", len(r)-a.opt.MaskPrefix-a.opt.MaskSuffix) + string(r[len(r)-a.opt.MaskSuffix:])
	case "hash":
		m := hmac.New(sha256.New, a.key)
		m.Write([]byte(n))
		return "h:" + hex.EncodeToString(m.Sum(nil)[:16])
	}
	return n
}

type callRow struct {
	CallID         string     `json:"call_id"`
	Start          time.Time  `json:"start"`
	End            *time.Time `json:"end"`
	Node           string     `json:"node_id"`
	Type           string     `json:"call_type"`
	TrafficClass   string     `json:"traffic_class"`
	InGateway      string     `json:"in_gateway"`
	OutGateway     string     `json:"out_gateway"`
	Caller         *string    `json:"caller"`
	Destination    *string    `json:"destination"`
	Answered       bool       `json:"answered"`
	FinalSIP       *int       `json:"final_sip_code"`
	ResponseClass  *string    `json:"response_class"`
	HangupCause    *string    `json:"hangup_cause"`
	DurationMs     *float64   `json:"act_ms"`
	PDDms          *float64   `json:"pdd_ms"`
	MOS            *float64   `json:"mos_worst"`
	SIPCallIDs     []string   `json:"sip_call_ids"`
	HomerLink      string     `json:"homer_link,omitempty"`
	SIPNotRetained bool       `json:"sip_not_retained"`
}

const callCols = `call_id, start_at, end_at, node_id, call_type, traffic_class, in_gateway, out_gateway, caller_number,
 destination_number, answered, final_sip_code, response_class, hangup_cause, act_ms, pdd_ms, mos_worst, sip_call_ids`

func scanCall(r pgx.Row) (callRow, error) {
	var c callRow
	err := r.Scan(&c.CallID, &c.Start, &c.End, &c.Node, &c.Type, &c.TrafficClass, &c.InGateway, &c.OutGateway,
		&c.Caller, &c.Destination, &c.Answered, &c.FinalSIP, &c.ResponseClass, &c.HangupCause, &c.DurationMs, &c.PDDms, &c.MOS, &c.SIPCallIDs)
	return c, err
}

func (a *API) decorate(c *callRow) {
	end := c.Start
	if c.End != nil {
		end = *c.End
	}
	c.HomerLink = HomerLink(a.opt.HomerURL, c.SIPCallIDs, c.Start, end, a.opt.HomerRetention, a.now())
	c.SIPNotRetained = end.Before(a.now().Add(-a.opt.HomerRetention))
}

func (a *API) listCalls(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	to := a.now()
	from := to.Add(-time.Hour)
	var err error
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			writeJSON(w, 400, map[string]string{"error": "from must be RFC3339"})
			return
		}
	}
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			writeJSON(w, 400, map[string]string{"error": "to must be RFC3339"})
			return
		}
	}
	if to.Sub(from) > 31*24*time.Hour || !to.After(from) {
		writeJSON(w, 400, map[string]string{"error": "time range must be positive and at most 31 days"})
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	conds := []string{"start_at >= $1", "start_at < $2"}
	args := []any{from, to}
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if v := q.Get("gateway"); v != "" {
		add("(in_gateway = $%[1]d OR out_gateway = $%[1]d)", v)
	}
	if v := q.Get("call_type"); v != "" {
		add("call_type = $%d", v)
	}
	if v := q.Get("result_class"); v != "" {
		add("response_class = $%d", v)
	}
	if v := q.Get("hangup_cause"); v != "" {
		add("hangup_cause = $%d", v)
	}
	if v := q.Get("number"); v != "" {
		f := a.numberForm(v)
		add("(caller_number = $%[1]d OR destination_number = $%[1]d)", f)
	}
	if v := q.Get("sip_call_id"); v != "" {
		add("$%d = ANY(sip_call_ids)", v)
	}
	if v := q.Get("min_duration_ms"); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			add("act_ms >= $%d", n)
		}
	}
	if q.Get("include_test") != "true" {
		conds = append(conds, "traffic_class <> 'test_excluded'")
	}
	args = append(args, limit)
	sql := "SELECT " + callCols + " FROM calls WHERE " + strings.Join(conds, " AND ") +
		fmt.Sprintf(" ORDER BY start_at DESC LIMIT $%d", len(args))
	rows, err := a.pool.Query(r.Context(), sql, args...)
	if err != nil {
		a.log.Warn("list calls", "err", err.Error())
		writeJSON(w, 500, map[string]string{"error": "query failed"})
		return
	}
	defer rows.Close()
	out := []callRow{}
	for rows.Next() {
		c, err := scanCall(rows)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "scan failed"})
			return
		}
		a.decorate(&c)
		out = append(out, c)
	}
	writeJSON(w, 200, map[string]any{"calls": out, "from": from, "to": to})
}

func (a *API) getCall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("call_id")
	if len(id) == 0 || len(id) > 128 {
		writeJSON(w, 400, map[string]string{"error": "bad call_id"})
		return
	}
	c, err := scanCall(a.pool.QueryRow(r.Context(), "SELECT "+callCols+" FROM calls WHERE call_id=$1 ORDER BY start_at DESC LIMIT 1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "query failed"})
		return
	}
	a.decorate(&c)
	var detail struct {
		Media json.RawMessage `json:"media"`
		Extra map[string]any  `json:"timings"`
	}
	var media []byte
	var dc, srd, pdd, ad, aht, act *float64
	var ner, producer, release, block *string
	_ = a.pool.QueryRow(r.Context(), `SELECT media, d_create_ms, srd_ms, pdd_ms, answer_delay_ms, aht_ms, act_ms, ner_category, producer,
		release_party, block_reason FROM calls WHERE call_id=$1 AND start_at=$2`, id, c.Start).Scan(&media, &dc, &srd, &pdd, &ad, &aht, &act,
		&ner, &producer, &release, &block)
	detail.Media = media
	detail.Extra = map[string]any{"d_create_ms": dc, "srd_ms": srd, "pdd_ms": pdd, "answer_delay_ms": ad, "aht_ms": aht, "act_ms": act,
		"ner_category": ner, "producer": producer, "release_party": release, "block_reason": block}
	rows, err := a.pool.Query(r.Context(), `SELECT leg_id, leg_role, parent_leg_id, direction, sip_call_id, sofia_profile, gateway,
		created_at, answered_at, hangup_at, hangup_cause, sip_term_status, sip_invite_failure_status, sip_hangup_disposition,
		media_bypassed, rtp FROM legs WHERE call_id=$1 ORDER BY created_at`, id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "query failed"})
		return
	}
	defer rows.Close()
	type leg struct {
		LegID       string          `json:"leg_id"`
		Role        string          `json:"leg_role"`
		Parent      *string         `json:"parent_leg_id"`
		Direction   *string         `json:"direction"`
		SIPCallID   *string         `json:"sip_call_id"`
		Profile     *string         `json:"sofia_profile"`
		Gateway     *string         `json:"gateway"`
		Created     time.Time       `json:"created_at"`
		Answered    *time.Time      `json:"answered_at"`
		Hangup      *time.Time      `json:"hangup_at"`
		Cause       *string         `json:"hangup_cause"`
		Term        *int            `json:"sip_term_status"`
		InvFail     *int            `json:"sip_invite_failure_status"`
		Disposition *string         `json:"sip_hangup_disposition"`
		Bypassed    *bool           `json:"media_bypassed"`
		RTP         json.RawMessage `json:"rtp"`
	}
	var legs []leg
	for rows.Next() {
		var l leg
		var rtp []byte
		if err := rows.Scan(&l.LegID, &l.Role, &l.Parent, &l.Direction, &l.SIPCallID, &l.Profile, &l.Gateway, &l.Created, &l.Answered,
			&l.Hangup, &l.Cause, &l.Term, &l.InvFail, &l.Disposition, &l.Bypassed, &rtp); err != nil {
			writeJSON(w, 500, map[string]string{"error": "scan failed"})
			return
		}
		l.RTP = rtp
		legs = append(legs, l)
	}
	writeJSON(w, 200, map[string]any{"call": c, "detail": detail, "legs": legs})
}

// TestRunRequest registers a test run. Offered CPS / AHT / Erlang are the
// owner's PLANNED values and are stored and shown as such.
type TestRunRequest struct {
	Label         string          `json:"label"`
	Start         time.Time       `json:"start"`
	End           time.Time       `json:"end"`
	PlannedCPS    json.RawMessage `json:"planned_cps"` // number or [{"from":"RFC3339","cps":10}, ...]
	PlannedAHTs   *float64        `json:"planned_aht_s"`
	PlannedErlang *float64        `json:"planned_erlang"`
	Notes         string          `json:"notes"`
}

func (a *API) createTestRun(w http.ResponseWriter, r *http.Request) {
	var req TestRunRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	if req.Label == "" || len(req.Label) > 200 || !req.End.After(req.Start) || req.End.Sub(req.Start) > 7*24*time.Hour {
		writeJSON(w, 400, map[string]string{"error": "label required; end must be after start; at most 7 days"})
		return
	}
	if req.PlannedErlang == nil && req.PlannedAHTs != nil {
		if cps, ok := constantCPS(req.PlannedCPS); ok {
			e := cps * *req.PlannedAHTs
			req.PlannedErlang = &e
		}
	}
	var planned any
	if len(req.PlannedCPS) > 0 {
		planned = []byte(req.PlannedCPS)
	}
	var id int64
	err := a.pool.QueryRow(r.Context(), `INSERT INTO test_runs (label, start_at, end_at, planned_cps, planned_aht_s, planned_erlang, notes)
		VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`, req.Label, req.Start, req.End, planned, req.PlannedAHTs, req.PlannedErlang, req.Notes).Scan(&id)
	if err != nil {
		a.log.Warn("create test run", "err", err.Error())
		writeJSON(w, 500, map[string]string{"error": "insert failed"})
		return
	}
	_, _ = a.pool.Exec(r.Context(), `INSERT INTO alert_annotations (at, end_at, source, title, text, tags) VALUES ($1,$2,'test_run',$3,$4,$5)`,
		req.Start, req.End, "test run "+strconv.FormatInt(id, 10)+": "+req.Label, req.Notes, []string{"test_run", "run:" + strconv.FormatInt(id, 10)})
	// Calls already finalized inside the window must be re-classified; the
	// processor re-finalizes calls when told so through processing_status.
	_, _ = a.pool.Exec(r.Context(), `INSERT INTO processing_status (component, key, value) VALUES ('processor','reclassify:'||$1, $2)
		ON CONFLICT (component, key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`,
		strconv.FormatInt(id, 10), fmt.Sprintf(`{"from":%q,"to":%q}`, req.Start.Format(time.RFC3339), req.End.Format(time.RFC3339)))
	writeJSON(w, 201, map[string]any{"id": id, "planned_erlang": req.PlannedErlang, "note": "offered values are the owner's planned values, not measurements"})
}

func constantCPS(raw json.RawMessage) (float64, bool) {
	var f float64
	if len(raw) > 0 && json.Unmarshal(raw, &f) == nil {
		return f, true
	}
	return 0, false
}

func (a *API) listTestRuns(w http.ResponseWriter, r *http.Request) {
	rows, err := a.pool.Query(context.Background(), `SELECT id, label, start_at, end_at, planned_cps, planned_aht_s, planned_erlang, notes
		FROM test_runs ORDER BY start_at DESC LIMIT 200`)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "query failed"})
		return
	}
	defer rows.Close()
	type run struct {
		ID     int64           `json:"id"`
		Label  string          `json:"label"`
		Start  time.Time       `json:"start"`
		End    time.Time       `json:"end"`
		CPS    json.RawMessage `json:"planned_cps"`
		AHT    *float64        `json:"planned_aht_s"`
		Erlang *float64        `json:"planned_erlang"`
		Notes  *string         `json:"notes"`
	}
	out := []run{}
	for rows.Next() {
		var x run
		var cps []byte
		if err := rows.Scan(&x.ID, &x.Label, &x.Start, &x.End, &cps, &x.AHT, &x.Erlang, &x.Notes); err == nil {
			x.CPS = cps
			out = append(out, x)
		}
	}
	writeJSON(w, 200, map[string]any{"test_runs": out})
}

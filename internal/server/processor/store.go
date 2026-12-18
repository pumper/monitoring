package processor

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/kpi"
)

// Store persists processor state in the monitoring PostgreSQL.
type Store struct {
	Pool *pgxpool.Pool
}

// InsertRawEvents writes raw events with a multi-row INSERT ... ON CONFLICT DO
// NOTHING (dedup by event_id). COPY cannot skip duplicates, and replays are
// expected, so a staging COPY + INSERT SELECT is used for large batches.
func (s *Store) InsertRawEvents(ctx context.Context, tx pgx.Tx, evs []event.Event) (map[string]bool, error) {
	if len(evs) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE IF NOT EXISTS raw_stage (LIKE raw_events INCLUDING DEFAULTS) ON COMMIT DELETE ROWS`); err != nil {
		return nil, err
	}
	rows := make([][]any, 0, len(evs))
	for i := range evs {
		e := &evs[i]
		env, _ := json.Marshal(e)
		rows = append(rows, []any{e.EventID, e.OccurredAt, e.ReceivedAt, e.NodeID, e.EventType, nullStr(e.CallID), nullStr(e.LegID), env})
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"raw_stage"},
		[]string{"event_id", "occurred_at", "received_at", "node_id", "event_type", "call_id", "leg_id", "envelope"},
		pgx.CopyFromRows(rows)); err != nil {
		return nil, err
	}
	r, err := tx.Query(ctx, `INSERT INTO raw_events SELECT DISTINCT ON (event_id, occurred_at) * FROM raw_stage
		ON CONFLICT DO NOTHING RETURNING event_id`)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(r, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `TRUNCATE raw_stage`)
	fresh := make(map[string]bool, len(ids))
	for _, id := range ids {
		fresh[id] = true
	}
	return fresh, err
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func nullInt(m map[string]int64, k string) any {
	if v, ok := m[k]; ok {
		return v
	}
	return nil
}

func nullS(m map[string]string, k string) any {
	if v, ok := m[k]; ok && v != "" {
		return v
	}
	return nil
}

// UpsertLegs merges accumulated leg updates. The SQL merge mirrors
// LegUpdate.Apply: earliest timestamps win (LEAST ignores NULL), non-null
// fields overwrite only when the incoming value is present, so the result is
// independent of batch boundaries and replays.
func (s *Store) UpsertLegs(ctx context.Context, tx pgx.Tx, legs []*LegUpdate) error {
	b := &pgx.Batch{}
	for _, l := range legs {
		var rtp any
		if l.RTP != nil {
			rtp, _ = json.Marshal(l.RTP)
		}
		var mb any
		if l.MediaBypassed != nil {
			mb = *l.MediaBypassed
		}
		gw := nullS(l.Str, "gateway")
		if gw == nil && l.Role != "b_leg" {
			gw = nullS(l.Str, "inbound_gateway") // A-leg: gateway it arrived on
		}
		b.Queue(`
INSERT INTO legs (leg_id, created_at, call_id, node_id, core_uuid, leg_role, parent_leg_id, direction, test_traffic,
  sip_call_id, sip_from_tag, sip_to_tag, sofia_profile, gateway, egress_gateway, caller_number, destination_number,
  callee_number, remote_ip, read_codec, write_codec, media_bypassed, outgoing_at, progress_at, progress_media_at,
  answered_at, bridged_at, hangup_at, hangup_complete_at, hangup_cause, hangup_cause_q850, sip_term_status,
  sip_invite_failure_status, sip_hangup_disposition, originate_disposition, proto_specific_hangup_cause, billmsec,
  rtp, first_event_at, last_event_at, event_count, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,
  $31,$32,$33,$34,$35,$36,$37,$38,$39,$40,$41, now())
ON CONFLICT (leg_id, created_at) DO UPDATE SET
  leg_role = CASE WHEN legs.leg_role = 'unknown' THEN EXCLUDED.leg_role ELSE legs.leg_role END,
  parent_leg_id = COALESCE(legs.parent_leg_id, EXCLUDED.parent_leg_id),
  direction = COALESCE(legs.direction, EXCLUDED.direction),
  test_traffic = legs.test_traffic OR EXCLUDED.test_traffic,
  sip_call_id = COALESCE(EXCLUDED.sip_call_id, legs.sip_call_id),
  sip_from_tag = COALESCE(EXCLUDED.sip_from_tag, legs.sip_from_tag),
  sip_to_tag = COALESCE(EXCLUDED.sip_to_tag, legs.sip_to_tag),
  sofia_profile = COALESCE(EXCLUDED.sofia_profile, legs.sofia_profile),
  gateway = COALESCE(EXCLUDED.gateway, legs.gateway),
  egress_gateway = COALESCE(EXCLUDED.egress_gateway, legs.egress_gateway),
  caller_number = COALESCE(EXCLUDED.caller_number, legs.caller_number),
  destination_number = COALESCE(EXCLUDED.destination_number, legs.destination_number),
  callee_number = COALESCE(EXCLUDED.callee_number, legs.callee_number),
  remote_ip = COALESCE(EXCLUDED.remote_ip, legs.remote_ip),
  read_codec = COALESCE(EXCLUDED.read_codec, legs.read_codec),
  write_codec = COALESCE(EXCLUDED.write_codec, legs.write_codec),
  media_bypassed = CASE WHEN legs.media_bypassed OR EXCLUDED.media_bypassed THEN true ELSE COALESCE(EXCLUDED.media_bypassed, legs.media_bypassed) END,
  outgoing_at = LEAST(legs.outgoing_at, EXCLUDED.outgoing_at),
  progress_at = LEAST(legs.progress_at, EXCLUDED.progress_at),
  progress_media_at = LEAST(legs.progress_media_at, EXCLUDED.progress_media_at),
  answered_at = LEAST(legs.answered_at, EXCLUDED.answered_at),
  bridged_at = LEAST(legs.bridged_at, EXCLUDED.bridged_at),
  hangup_at = LEAST(legs.hangup_at, EXCLUDED.hangup_at),
  hangup_complete_at = LEAST(legs.hangup_complete_at, EXCLUDED.hangup_complete_at),
  hangup_cause = COALESCE(EXCLUDED.hangup_cause, legs.hangup_cause),
  hangup_cause_q850 = COALESCE(EXCLUDED.hangup_cause_q850, legs.hangup_cause_q850),
  sip_term_status = COALESCE(EXCLUDED.sip_term_status, legs.sip_term_status),
  sip_invite_failure_status = COALESCE(EXCLUDED.sip_invite_failure_status, legs.sip_invite_failure_status),
  sip_hangup_disposition = COALESCE(EXCLUDED.sip_hangup_disposition, legs.sip_hangup_disposition),
  originate_disposition = COALESCE(EXCLUDED.originate_disposition, legs.originate_disposition),
  proto_specific_hangup_cause = COALESCE(EXCLUDED.proto_specific_hangup_cause, legs.proto_specific_hangup_cause),
  billmsec = COALESCE(EXCLUDED.billmsec, legs.billmsec),
  rtp = COALESCE(EXCLUDED.rtp, legs.rtp),
  first_event_at = LEAST(legs.first_event_at, EXCLUDED.first_event_at),
  last_event_at = GREATEST(legs.last_event_at, EXCLUDED.last_event_at),
  event_count = legs.event_count + EXCLUDED.event_count,
  updated_at = now()`,
			l.LegID, l.CreatedAt, l.CallID, l.NodeID, nullStr(l.CoreUUID), l.Role, nullStr(l.ParentLegID), nullStr(l.Direction), l.TestTraffic,
			nullS(l.Str, "sip_call_id"), nullS(l.Str, "sip_from_tag"), nullS(l.Str, "sip_to_tag"), nullS(l.Str, "sofia_profile"),
			gw, nullS(l.Str, "egress_gateway"), nullS(l.Str, "caller_number"), nullS(l.Str, "destination_number"),
			nullS(l.Str, "callee_number"), nullS(l.Str, "remote_ip"), nullS(l.Str, "read_codec"), nullS(l.Str, "write_codec"), mb,
			nullTime(l.Times["outgoing"]), nullTime(l.Times["progress"]), nullTime(l.Times["progress_media"]),
			nullTime(l.Times["answered"]), nullTime(l.Times["bridged"]), nullTime(l.Times["hangup"]), nullTime(l.Times["hangup_complete"]),
			nullS(l.Str, "hangup_cause"), nullInt(l.Int, "hangup_cause_q850"), nullInt(l.Int, "sip_term_status"),
			nullInt(l.Int, "sip_invite_failure_status"), nullS(l.Str, "sip_hangup_disposition"), nullS(l.Str, "originate_disposition"),
			nullS(l.Str, "proto_specific_hangup_cause"), nullInt(l.Int, "billmsec"), rtp, l.First, l.Last, len(l.EventIDs))
	}
	return tx.SendBatch(ctx, b).Close()
}

// CallsReady returns call ids that need (re)finalization: all legs complete
// and no leg changed for `settle` (by arrival time, updated_at), or legs still
// open but silent for `maxOpen` (finalized as incomplete). A call is ready
// again whenever a leg changed after its last finalization. Arrival time is
// used, not event time, so late or replayed historic events are handled.
func (s *Store) CallsReady(ctx context.Context, settle, maxOpen time.Duration, limit int) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `
WITH changed AS (
  SELECT call_id, max(updated_at) AS upd, bool_and(hangup_complete_at IS NOT NULL) AS done
  FROM legs
  WHERE updated_at > now() - interval '7 days'
  GROUP BY call_id
)
SELECT ch.call_id FROM changed ch
LEFT JOIN LATERAL (SELECT max(finalized_at) AS fin FROM calls c WHERE c.call_id = ch.call_id) f ON true
WHERE (f.fin IS NULL OR ch.upd > f.fin)
  AND ((ch.done AND ch.upd < now() - $1::interval) OR (NOT ch.done AND ch.upd < now() - $2::interval))
LIMIT $3`, settle.String(), maxOpen.String(), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LoadLegs loads the KPI view of all legs of the given calls.
func (s *Store) LoadLegs(ctx context.Context, callIDs []string) (map[string][]*kpi.Leg, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT leg_id, call_id, node_id, leg_role, COALESCE(parent_leg_id,''), COALESCE(direction,''), test_traffic,
  COALESCE(sip_call_id,''), COALESCE(sofia_profile,''), COALESCE(gateway,''), COALESCE(egress_gateway,''),
  COALESCE(remote_ip,''), COALESCE(caller_number,''), COALESCE(destination_number,''),
  created_at, outgoing_at, progress_at, progress_media_at, answered_at, bridged_at, hangup_at, hangup_complete_at,
  COALESCE(hangup_cause,''), COALESCE(sip_term_status,0), COALESCE(sip_invite_failure_status,0),
  COALESCE(sip_hangup_disposition,''), COALESCE(proto_specific_hangup_cause,''), media_bypassed,
  COALESCE(read_codec,''), rtp
FROM legs WHERE call_id = ANY($1)`, callIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]*kpi.Leg{}
	for rows.Next() {
		var l kpi.Leg
		var gw string
		var tOut, tProg, tPM, tAns, tBr, tH, tHC *time.Time
		var rtp []byte
		if err := rows.Scan(&l.LegID, &l.CallID, &l.NodeID, &l.Role, &l.ParentLegID, &l.Direction, &l.TestTraffic,
			&l.SIPCallID, &l.Profile, &gw, &l.EgressGateway, &l.RemoteIP, &l.Caller, &l.Destination,
			&l.Created, &tOut, &tProg, &tPM, &tAns, &tBr, &tH, &tHC, &l.HangupCause, &l.SIPTermStatus,
			&l.SIPInviteFailureStatus, &l.SIPHangupDisposition, &l.ProtoSpecificCause, &l.MediaBypassed, &l.ReadCodec, &rtp); err != nil {
			return nil, err
		}
		if l.Role == "b_leg" {
			l.Gateway = gw
		} else {
			l.InboundGateway = gw
		}
		for dst, src := range map[*time.Time]*time.Time{&l.Outgoing: tOut, &l.Progress: tProg, &l.ProgressMedia: tPM,
			&l.Answered: tAns, &l.Bridged: tBr, &l.Hangup: tH, &l.HangupComplete: tHC} {
			if src != nil {
				*dst = src.UTC()
			}
		}
		l.Created = l.Created.UTC()
		if len(rtp) > 0 {
			_ = json.Unmarshal(rtp, &l.RTP)
		}
		out[l.CallID] = append(out[l.CallID], &l)
	}
	return out, rows.Err()
}

// TestRuns loads runs overlapping [from,to].
func (s *Store) TestRuns(ctx context.Context, from, to time.Time) ([]kpi.TestRun, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, start_at, end_at FROM test_runs WHERE end_at > $1 AND start_at < $2`, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (kpi.TestRun, error) {
		var t kpi.TestRun
		err := r.Scan(&t.ID, &t.Start, &t.End)
		return t, err
	})
}

// UpsertCall writes the derived call row (idempotent; re-finalization
// replaces the row and increments finalize_count).
func (s *Store) UpsertCall(ctx context.Context, tx pgx.Tx, c *kpi.Call, class string, runID int64, caller, dest string) error {
	var media any
	if c.Media != nil {
		media, _ = json.Marshal(c.Media)
	}
	var aID, bID, aCause any
	if c.ALeg != nil {
		aID, aCause = c.ALeg.LegID, nullStr(c.ALeg.HangupCause)
	}
	if c.BLeg != nil {
		bID = c.BLeg.LegID
	}
	var bCreated, bProg, aProg, ans any
	if c.BLeg != nil {
		bCreated, bProg, ans = nullTime(c.BLeg.Created), nullTime(c.BLeg.Progress), nullTime(c.BLeg.Answered)
	} else if c.ALeg != nil {
		ans = nullTime(c.ALeg.Answered)
	}
	if c.ALeg != nil {
		aProg = nullTime(c.ALeg.Progress)
	}
	var run any
	if runID > 0 {
		run = runID
	}
	var worst any
	if c.Media != nil && c.Media.WorstMOS != nil {
		worst = *c.Media.WorstMOS
	}
	_, err := tx.Exec(ctx, `
DELETE FROM calls WHERE call_id = $1 AND start_at <> $2`, c.CallID, c.Start)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO calls (call_id, start_at, end_at, node_id, call_type, traffic_class, test_run_id, a_leg_id, b_leg_id, b_leg_count,
  in_gateway, out_gateway, destination_group, caller_number, destination_number, is_bid, is_seizure, answered, a_answered,
  b_created_at, b_progress_at, a_progress_at, answer_at, d_create_ms, srd_ms, pdd_ms, answer_delay_ms, aht_ms, act_ms,
  final_sip_code, response_class, ner_category, producer, release_party, hangup_cause, a_hangup_cause, eligible, blocked,
  block_reason, media_bypassed, mos_worst, media, sip_call_ids, legs_complete, finalized_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,
  $31,$32,$33,$34,$35,$36,$37,$38,$39,$40,$41,$42,$43,$44, now())
ON CONFLICT (call_id, start_at) DO UPDATE SET
  end_at=EXCLUDED.end_at, call_type=EXCLUDED.call_type, traffic_class=EXCLUDED.traffic_class, test_run_id=EXCLUDED.test_run_id,
  a_leg_id=EXCLUDED.a_leg_id, b_leg_id=EXCLUDED.b_leg_id, b_leg_count=EXCLUDED.b_leg_count, in_gateway=EXCLUDED.in_gateway,
  out_gateway=EXCLUDED.out_gateway, destination_group=EXCLUDED.destination_group, caller_number=EXCLUDED.caller_number,
  destination_number=EXCLUDED.destination_number, is_bid=EXCLUDED.is_bid, is_seizure=EXCLUDED.is_seizure,
  answered=EXCLUDED.answered, a_answered=EXCLUDED.a_answered, b_created_at=EXCLUDED.b_created_at,
  b_progress_at=EXCLUDED.b_progress_at, a_progress_at=EXCLUDED.a_progress_at, answer_at=EXCLUDED.answer_at,
  d_create_ms=EXCLUDED.d_create_ms, srd_ms=EXCLUDED.srd_ms, pdd_ms=EXCLUDED.pdd_ms, answer_delay_ms=EXCLUDED.answer_delay_ms,
  aht_ms=EXCLUDED.aht_ms, act_ms=EXCLUDED.act_ms, final_sip_code=EXCLUDED.final_sip_code, response_class=EXCLUDED.response_class,
  ner_category=EXCLUDED.ner_category, producer=EXCLUDED.producer, release_party=EXCLUDED.release_party,
  hangup_cause=EXCLUDED.hangup_cause, a_hangup_cause=EXCLUDED.a_hangup_cause, eligible=EXCLUDED.eligible,
  blocked=EXCLUDED.blocked, block_reason=EXCLUDED.block_reason, media_bypassed=EXCLUDED.media_bypassed,
  mos_worst=EXCLUDED.mos_worst, media=EXCLUDED.media, sip_call_ids=EXCLUDED.sip_call_ids,
  legs_complete=EXCLUDED.legs_complete, finalized_at=now(), finalize_count=calls.finalize_count+1`,
		c.CallID, c.Start, nullTime(c.End), c.NodeID, c.Type, class, run, aID, bID, len(c.BLegs),
		c.InGateway, c.OutGateway, c.DestGroup, nullStr(caller), nullStr(dest), c.IsBid, c.IsSeizure, c.Answered,
		c.ALeg != nil && !c.ALeg.Answered.IsZero(), bCreated, bProg, aProg, ans,
		c.DCreate, c.SRD, c.PDD, c.AnswerDelay, c.AHT, c.ACT, c.FinalSIP, c.RespClass, nullStr(c.NERCat), c.Producer,
		c.ReleaseParty, nullStr(c.HangupCause), aCause, c.Eligible, c.Blocked, nullStr(c.BlockReason), c.MediaBypassed,
		worst, media, nonNilStrings(c.SIPCallIDs), c.Complete)
	return err
}

// WriteSlots upserts slot rows (full replacement: slots are recomputed from
// the calls table, so re-finalization never double counts).
func (s *Store) WriteSlots(ctx context.Context, tx pgx.Tx, slots map[kpi.Key]*kpi.Slot, finalized bool) error {
	b := &pgx.Batch{}
	for k, sl := range slots {
		counters, _ := json.Marshal(sl.C)
		hist, _ := json.Marshal(map[string]any{"h": sl.H, "cps_in": sl.CPSIn, "cps_out": sl.CPSOut})
		maps, _ := json.Marshal(sl.M)
		b.Queue(`
INSERT INTO kpi_slots (slot_start, slot_len, node_id, in_gateway, out_gateway, call_type, destination_group, traffic_class,
  counters, histograms, maps, finalized, computed_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12, now())
ON CONFLICT (slot_len, slot_start, node_id, in_gateway, out_gateway, call_type, destination_group, traffic_class)
DO UPDATE SET counters=EXCLUDED.counters, histograms=EXCLUDED.histograms, maps=EXCLUDED.maps,
  finalized=EXCLUDED.finalized, computed_at=now(), compute_count=kpi_slots.compute_count+1`,
			k.Start, k.Len, k.Node, k.InGateway, k.OutGateway, k.CallType, k.DestGroup, k.TrafficClass,
			counters, hist, maps, finalized)
	}
	return tx.SendBatch(ctx, b).Close()
}

// DeleteSlots removes slot rows of a node/time range that no longer have
// calls (e.g. after a call moved slots on re-finalization).
func (s *Store) DeleteSlots(ctx context.Context, tx pgx.Tx, node string, l int, from, to time.Time) error {
	_, err := tx.Exec(ctx, `DELETE FROM kpi_slots WHERE node_id=$1 AND slot_len=$2 AND slot_start >= $3 AND slot_start < $4`, node, l, from, to)
	return err
}

// Exec helper for tests.
func (s *Store) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := s.Pool.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", sql, err)
	}
	return nil
}

// nonNilStrings returns an empty slice for nil: pgx sends a nil slice as SQL
// NULL, and calls.sip_call_ids is NOT NULL. Calls made only of legs without a
// SIP Call-ID (originate legs) have no ids.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

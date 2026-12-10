package normalize

import (
	"strconv"
	"strings"

	"github.com/pumper/monitoring/internal/esl"
)

// field maps an output key to ESL header candidates (first non-empty wins)
// and a type.
type field struct {
	key  string
	from []string
	typ  byte // 's' string, 'i' int64, 'f' float64, 'b' bool
}

// Whitelist (section 4.5, names verified against FreeSWITCH v1.11.4 source,
// see docs/VERIFICATION.md). Anything not listed here is dropped.
var commonFields = []field{
	{"channel_name", []string{"Channel-Name"}, 's'},
	{"channel_state", []string{"Channel-State"}, 's'},
	{"answer_state", []string{"Answer-State"}, 's'},
	{"sip_call_id", []string{"variable_sip_call_id"}, 's'},
	{"sip_from_tag", []string{"variable_sip_from_tag"}, 's'},
	{"sip_to_tag", []string{"variable_sip_to_tag"}, 's'},
	{"sofia_profile", []string{"variable_sofia_profile_name"}, 's'},
	{"gateway", []string{"variable_sip_gateway_name"}, 's'},    // outbound leg via a gateway
	{"inbound_gateway", []string{"variable_sip_gateway"}, 's'}, // inbound leg on a registering gateway (gw= in R-URI)
	{"egress_gateway", []string{"variable_pbx_cdr_egress_gateway"}, 's'},
	{"caller_number", []string{"Caller-Caller-ID-Number"}, 's'},
	{"callee_number", []string{"Caller-Callee-ID-Number"}, 's'},
	{"destination_number", []string{"Caller-Destination-Number"}, 's'},
	{"ani", []string{"Caller-ANI"}, 's'},
	{"remote_ip", []string{"variable_sip_network_ip", "Caller-Network-Addr"}, 's'},
	{"remote_port", []string{"variable_sip_network_port"}, 's'},
	{"read_codec", []string{"Channel-Read-Codec-Name"}, 's'},
	{"write_codec", []string{"Channel-Write-Codec-Name"}, 's'},
	{"bypass_media", []string{"variable_bypass_media"}, 'b'},
	{"proxy_media", []string{"variable_proxy_media"}, 'b'},
	{"originator", []string{"variable_originator"}, 's'},
	{"created_us", []string{"Caller-Channel-Created-Time"}, 'i'},
	{"answered_us", []string{"Caller-Channel-Answered-Time"}, 'i'},
	{"progress_us", []string{"Caller-Channel-Progress-Time"}, 'i'},
	{"progress_media_us", []string{"Caller-Channel-Progress-Media-Time"}, 'i'},
	{"hangup_us", []string{"Caller-Channel-Hangup-Time"}, 'i'},
	{"bridged_us", []string{"Caller-Channel-Bridged-Time"}, 'i'},
}

var hangupFields = []field{
	{"hangup_cause", []string{"Hangup-Cause", "variable_hangup_cause"}, 's'},
	{"hangup_cause_q850", []string{"variable_hangup_cause_q850"}, 'i'},
	{"sip_term_status", []string{"variable_sip_term_status"}, 'i'},
	{"sip_term_cause", []string{"variable_sip_term_cause"}, 'i'},
	{"sip_invite_failure_status", []string{"variable_sip_invite_failure_status"}, 'i'},
	{"sip_hangup_disposition", []string{"variable_sip_hangup_disposition"}, 's'},
	{"originate_disposition", []string{"variable_originate_disposition"}, 's'},
	{"proto_specific_hangup_cause", []string{"variable_proto_specific_hangup_cause"}, 's'},
	{"last_bridge_proto_specific_hangup_cause", []string{"variable_last_bridge_proto_specific_hangup_cause"}, 's'},
	{"start_us", []string{"variable_start_uepoch"}, 'i'},
	{"answer_us", []string{"variable_answer_uepoch"}, 'i'},
	{"progress_uepoch", []string{"variable_progress_uepoch"}, 'i'},
	{"progress_media_uepoch", []string{"variable_progress_media_uepoch"}, 'i'},
	{"end_us", []string{"variable_end_uepoch"}, 'i'},
	{"duration_s", []string{"variable_duration"}, 'i'},
	{"billsec", []string{"variable_billsec"}, 'i'},
	{"billmsec", []string{"variable_billmsec"}, 'i'},
	{"progressmsec", []string{"variable_progressmsec"}, 'i'},
	{"progress_mediamsec", []string{"variable_progress_mediamsec"}, 'i'},
	{"answermsec", []string{"variable_answermsec"}, 'i'},
	{"waitmsec", []string{"variable_waitmsec"}, 'i'},
	{"mduration", []string{"variable_mduration"}, 'i'},
	{"read_codec", []string{"variable_read_codec", "Channel-Read-Codec-Name"}, 's'},
	{"write_codec", []string{"variable_write_codec", "Channel-Write-Codec-Name"}, 's'},
	{"rtp_use_codec", []string{"variable_rtp_use_codec_name"}, 's'},
	// RTP statistics (switch_core_media.c set_stats; present without RTCP).
	{"rtp_in_raw_bytes", []string{"variable_rtp_audio_in_raw_bytes"}, 'i'},
	{"rtp_in_media_bytes", []string{"variable_rtp_audio_in_media_bytes"}, 'i'},
	{"rtp_in_packet_count", []string{"variable_rtp_audio_in_packet_count"}, 'i'},
	{"rtp_in_media_packet_count", []string{"variable_rtp_audio_in_media_packet_count"}, 'i'},
	{"rtp_in_skip_packet_count", []string{"variable_rtp_audio_in_skip_packet_count"}, 'i'},
	{"rtp_in_jitter_packet_count", []string{"variable_rtp_audio_in_jitter_packet_count"}, 'i'},
	{"rtp_in_dtmf_packet_count", []string{"variable_rtp_audio_in_dtmf_packet_count"}, 'i'},
	{"rtp_in_cng_packet_count", []string{"variable_rtp_audio_in_cng_packet_count"}, 'i'},
	{"rtp_in_flush_packet_count", []string{"variable_rtp_audio_in_flush_packet_count"}, 'i'},
	{"rtp_in_largest_jb_size", []string{"variable_rtp_audio_in_largest_jb_size"}, 'i'},
	{"rtp_in_jitter_min_variance", []string{"variable_rtp_audio_in_jitter_min_variance"}, 'f'},
	{"rtp_in_jitter_max_variance", []string{"variable_rtp_audio_in_jitter_max_variance"}, 'f'},
	{"rtp_in_jitter_loss_rate", []string{"variable_rtp_audio_in_jitter_loss_rate"}, 'f'},
	{"rtp_in_jitter_burst_rate", []string{"variable_rtp_audio_in_jitter_burst_rate"}, 'f'},
	{"rtp_in_mean_interval", []string{"variable_rtp_audio_in_mean_interval"}, 'f'},
	{"rtp_in_flaw_total", []string{"variable_rtp_audio_in_flaw_total"}, 'i'},
	{"rtp_in_quality_percentage", []string{"variable_rtp_audio_in_quality_percentage"}, 'f'},
	{"rtp_in_mos", []string{"variable_rtp_audio_in_mos"}, 'f'},
	{"rtp_out_raw_bytes", []string{"variable_rtp_audio_out_raw_bytes"}, 'i'},
	{"rtp_out_media_bytes", []string{"variable_rtp_audio_out_media_bytes"}, 'i'},
	{"rtp_out_packet_count", []string{"variable_rtp_audio_out_packet_count"}, 'i'},
	{"rtp_out_media_packet_count", []string{"variable_rtp_audio_out_media_packet_count"}, 'i'},
	{"rtp_out_skip_packet_count", []string{"variable_rtp_audio_out_skip_packet_count"}, 'i'},
	{"rtp_out_dtmf_packet_count", []string{"variable_rtp_audio_out_dtmf_packet_count"}, 'i'},
	{"rtp_out_cng_packet_count", []string{"variable_rtp_audio_out_cng_packet_count"}, 'i'},
	{"rtcp_packet_count", []string{"variable_rtp_audio_rtcp_packet_count"}, 'i'},
	{"rtcp_octet_count", []string{"variable_rtp_audio_rtcp_octet_count"}, 'i'},
}

var heartbeatFields = []field{
	{"session_count", []string{"Session-Count"}, 'i'},
	{"max_sessions", []string{"Max-Sessions"}, 'i'},
	{"sps_limit", []string{"Session-Per-Sec"}, 'i'}, // configured limit (verified live: 600)
	{"sps_last", []string{"Session-Per-Sec-Last"}, 'i'},
	{"sps_peak_5min", []string{"Session-Per-Sec-FiveMin"}, 'i'},
	{"sps_peak_max", []string{"Session-Per-Sec-Max"}, 'i'},
	{"session_peak_5min", []string{"Session-Peak-FiveMin"}, 'i'},
	{"session_peak_max", []string{"Session-Peak-Max"}, 'i'},
	{"session_since_startup", []string{"Session-Since-Startup"}, 'i'},
	{"idle_cpu", []string{"Idle-CPU"}, 'f'},
	{"uptime_msec", []string{"Uptime-msec"}, 'i'},
	{"fs_version", []string{"FreeSWITCH-Version"}, 's'},
	{"hostname", []string{"FreeSWITCH-Hostname"}, 's'},
}

var gatewayStateFields = []field{
	{"gateway", []string{"Gateway"}, 's'},
	{"state", []string{"State"}, 's'},
	{"ping_status", []string{"Ping-Status"}, 's'},
	{"status", []string{"Status"}, 'i'},
	{"phrase", []string{"Phrase"}, 's'},
}

func pick(ev *esl.Event, fs []field) map[string]any {
	m := make(map[string]any, len(fs))
	for _, f := range fs {
		var raw string
		for _, h := range f.from {
			if v := ev.Get(h); v != "" {
				raw = v
				break
			}
		}
		if raw == "" {
			continue // missing => absent => null downstream; never invented
		}
		switch f.typ {
		case 'i':
			if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
				// FreeSWITCH writes 0 for "never happened" timestamps.
				if strings.HasSuffix(f.key, "_us") && v == 0 {
					continue
				}
				m[f.key] = v
			}
		case 'f':
			if v, err := strconv.ParseFloat(raw, 64); err == nil {
				m[f.key] = v
			}
		case 'b':
			m[f.key] = truthy(raw)
		default:
			if len(raw) > 256 {
				raw = raw[:256]
			}
			m[f.key] = raw
		}
	}
	return m
}

func lifecycleData(ev *esl.Event, name string) map[string]any {
	m := pick(ev, commonFields)
	if name == "CHANNEL_HANGUP" || name == "CHANNEL_HANGUP_COMPLETE" {
		for k, v := range pick(ev, hangupFields) {
			m[k] = v
		}
	}
	// media_bypassed: true when bypass_media was in effect (verified variable
	// bypass_media, set by the PBX dialplan) or proxy_media; otherwise false
	// only when RTP evidence exists (packet counters), else absent.
	if b, ok := m["bypass_media"].(bool); ok && b {
		m["media_bypassed"] = true
	} else if _, ok := m["rtp_in_packet_count"]; ok {
		m["media_bypassed"] = false
	}
	return m
}

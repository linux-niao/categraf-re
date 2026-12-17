package heartbeat

import "testing"

func TestEnrollmentHeartbeatURL(t *testing.T) {
	cases := map[string]string{
		"https://n9e.example.com/v1/n9e/heartbeat":  "https://n9e.example.com/v1/n9e/agent/heartbeat",
		"https://n9e.example.com/v1/n9e/heartbeat/": "https://n9e.example.com/v1/n9e/agent/heartbeat",
		"https://n9e.example.com/custom/heartbeat":  "https://n9e.example.com/custom/heartbeat",
	}
	for input, expected := range cases {
		if actual := enrollmentHeartbeatURL(input); actual != expected {
			t.Errorf("enrollmentHeartbeatURL(%q)=%q, want %q", input, actual, expected)
		}
	}
}

func TestShouldClearCredentialForRetiredReenrollment(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{name: "retired asks for new ticket", status: 403, body: `{"err":"agent is retired; a fresh enrollment token is required"}`, want: true},
		{name: "revoked remains denied", status: 403, body: `{"err":"agent is revoked; administrator action is required"}`, want: false},
		{name: "quarantined remains denied", status: 403, body: `{"err":"agent is quarantined; administrator action is required"}`, want: false},
		{name: "other forbidden", status: 403, body: `{"err":"forbidden"}`, want: false},
		{name: "unauthorized handled by existing retry", status: 401, body: `{"err":"unauthorized"}`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldClearCredentialForRetiredReenrollment(tc.status, []byte(tc.body)); got != tc.want {
				t.Fatalf("shouldClearCredentialForRetiredReenrollment()=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestShouldClearCredentialForRejection(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{name: "explicit credential rejection", status: 401, body: "agent_credential_rejected: invalid", want: true},
		{name: "SQLite busy is transient", status: 503, body: "agent registry database is busy; retry heartbeat", want: false},
		{name: "legacy database error as 401", status: 401, body: "database is locked (5) (SQLITE_BUSY)", want: false},
		{name: "invalid enrollment ticket does not clear credential", status: 401, body: "invalid enrollment token", want: false},
		{name: "unrelated unauthorized response", status: 401, body: "agent identity mismatch", want: false},
		{name: "retired flow handled separately", status: 403, body: "agent is retired; a fresh enrollment token is required", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldClearCredentialForRejection(tc.status, []byte(tc.body)); got != tc.want {
				t.Fatalf("shouldClearCredentialForRejection()=%v, want %v", got, tc.want)
			}
		})
	}
}

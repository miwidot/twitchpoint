package twitch

import (
	"testing"
	"time"
)

func TestParseWatchStreak_Count(t *testing.T) {
	data := decode(t, `{"channel":{"self":{"watchStreakMilestone":{
		"watchStreakMilestone":{"value":"5","achievementTimestamp":"2026-10-26T18:00:00Z"},
		"expiresAt":"2026-10-27T18:00:00Z"}}}}`)
	ws, err := parseWatchStreak(data)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Known || ws.Count != 5 {
		t.Fatalf("got %+v, want known count 5", ws)
	}
	if !ws.AchievedAt.Equal(time.Date(2026, 10, 26, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("AchievedAt = %v", ws.AchievedAt)
	}
	if !ws.ExpiresAt.Equal(time.Date(2026, 10, 27, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("ExpiresAt = %v", ws.ExpiresAt)
	}
}

// A streak that ended comes back as "0" with no timestamp: that is a real
// zero, not "unknown".
func TestParseWatchStreak_EndedIsZero(t *testing.T) {
	data := decode(t, `{"channel":{"self":{"watchStreakMilestone":{
		"watchStreakMilestone":{"value":"0","achievementTimestamp":null}}}}}`)
	ws, err := parseWatchStreak(data)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Known || ws.Count != 0 {
		t.Fatalf("got %+v, want known count 0", ws)
	}
}

func TestParseWatchStreak_NoMilestone(t *testing.T) {
	ws, err := parseWatchStreak(decode(t, `{"channel":{"self":{"watchStreakMilestone":null}}}`))
	if err != nil || ws.Known {
		t.Fatalf("got %+v, %v; want unknown, no error", ws, err)
	}
}

func TestParseWatchStreak_Failures(t *testing.T) {
	for name, body := range map[string]string{
		"no channel": `{"channel":null}`,
		"no self":    `{"channel":{"self":null}}`,
		"bad value":  `{"channel":{"self":{"watchStreakMilestone":{"watchStreakMilestone":{"value":"lots"}}}}}`,
	} {
		if _, err := parseWatchStreak(decode(t, body)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// state NONE means no streak is running, whatever value says.
func TestParseWatchStreak_StateNone(t *testing.T) {
	for _, body := range []string{
		`{"channel":{"self":{"watchStreakMilestone":{"state":"NONE","watchStreakMilestone":{"value":"3"}}}}}`,
		`{"channel":{"self":{"watchStreakMilestone":{"watchStreakMilestone":{"value":"3","state":"NONE"}}}}}`,
	} {
		ws, err := parseWatchStreak(decode(t, body))
		if err != nil || !ws.Known || ws.Count != 0 {
			t.Fatalf("%s: got %+v, %v; want known count 0", body, ws, err)
		}
	}
	ws, err := parseWatchStreak(decode(t, `{"channel":{"self":{"watchStreakMilestone":{"state":"ACTIVE","watchStreakMilestone":{"value":"188"}}}}}`))
	if err != nil || !ws.Known || ws.Count != 188 {
		t.Fatalf("ACTIVE: got %+v, %v; want known count 188", ws, err)
	}
}

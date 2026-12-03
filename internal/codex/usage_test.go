package codex

import (
	"reflect"
	"slices"
	"testing"
)

func TestReadUsage(t *testing.T) {
	fiveHourLeft, weeklyLeft := 75.0, 40.0
	fiveHourResets, weeklyResets := int64(1700000000), int64(1700600000)
	resetCredits := 2
	account := map[string]appServerReply{
		"initialize":   {Result: `{}`},
		"account/read": {Result: `{"account":{"email":"user@example.com"}}`},
	}
	tests := []struct {
		name    string
		limits  appServerReply
		want    Usage
		wantErr string
	}{
		{
			name: "account and limits",
			limits: appServerReply{Result: `{
				"rateLimits":{"planType":"free"},
				"rateLimitsByLimitId":{"codex":{
					"planType":"plus",
					"primary":{"usedPercent":25,"windowDurationMins":300,"resetsAt":1700000000},
					"secondary":{"usedPercent":60,"windowDurationMins":10080,"resetsAt":1700600000}
				}},
				"rateLimitResetCredits":{"availableCount":2}
			}`},
			want: Usage{
				Email:             "user@example.com",
				Plan:              "plus",
				FiveHourRemaining: &fiveHourLeft,
				FiveHourResetsAt:  &fiveHourResets,
				WeeklyRemaining:   &weeklyLeft,
				WeeklyResetsAt:    &weeklyResets,
				ResetCredits:      &resetCredits,
			},
		},
		{
			name:    "remote error keeps email",
			limits:  appServerReply{Error: "limits unavailable"},
			want:    Usage{Email: "user@example.com"},
			wantErr: "account/rateLimits/read: limits unavailable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			replies := map[string]appServerReply{"account/rateLimits/read": tt.limits}
			for method, reply := range account {
				replies[method] = reply
			}
			codexHome, logPath := setupAppServer(t, replies)

			usage, err := ReadUsage(codexHome)

			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Fatalf("ReadUsage() error = %v, want %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(usage, tt.want) {
				t.Errorf("ReadUsage() = %+v, want %+v", usage, tt.want)
			}
			var methods []string
			for _, request := range readAppServerLog(t, logPath, codexHome) {
				methods = append(methods, request.Method)
				if request.Method == "account/read" && string(request.Params) != `{"refreshToken":false}` {
					t.Errorf("account/read params = %s, want refreshToken false", request.Params)
				}
			}
			if want := []string{"initialize", "initialized", "account/read", "account/rateLimits/read"}; !slices.Equal(methods, want) {
				t.Errorf("requests = %q, want %q", methods, want)
			}
		})
	}
}

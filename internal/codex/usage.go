package codex

import (
	"context"
	"encoding/json"
	"time"
)

type quotaWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins *int    `json:"windowDurationMins"`
	ResetsAt           *int64  `json:"resetsAt"`
}

type quotaBucket struct {
	PlanType  string       `json:"planType"`
	Primary   *quotaWindow `json:"primary"`
	Secondary *quotaWindow `json:"secondary"`
}

type resetCredits struct {
	AvailableCount int `json:"availableCount"`
}

type quotaResult struct {
	Email                 string                 `json:"-"`
	RateLimits            quotaBucket            `json:"rateLimits"`
	RateLimitsByLimitID   map[string]quotaBucket `json:"rateLimitsByLimitId"`
	RateLimitResetCredits *resetCredits          `json:"rateLimitResetCredits"`
}

type accountInfo struct {
	Email string `json:"email"`
}

type accountResult struct {
	Account *accountInfo `json:"account"`
}

type Usage struct {
	Email             string
	Plan              string
	FiveHourRemaining *float64
	FiveHourResetsAt  *int64
	WeeklyRemaining   *float64
	WeeklyResetsAt    *int64
	ResetCredits      *int
}

func ReadUsage(codexHome string) (Usage, error) {
	var usage Usage

	result, err := readUsage(codexHome)
	usage.Email = result.Email
	if err != nil {
		return usage, err
	}

	bucket := result.RateLimits
	if codex, ok := result.RateLimitsByLimitID["codex"]; ok {
		bucket = codex
	}
	usage.Plan = bucket.PlanType

	for _, window := range []*quotaWindow{bucket.Primary, bucket.Secondary} {
		if window == nil || window.WindowDurationMins == nil {
			continue
		}
		remaining := 100 - window.UsedPercent
		switch *window.WindowDurationMins {
		case 300:
			usage.FiveHourRemaining = &remaining
			usage.FiveHourResetsAt = window.ResetsAt
		case 10080:
			usage.WeeklyRemaining = &remaining
			usage.WeeklyResetsAt = window.ResetsAt
		}
	}
	if result.RateLimitResetCredits != nil {
		usage.ResetCredits = &result.RateLimitResetCredits.AvailableCount
	}
	return usage, nil
}

func readUsage(codexHome string) (quotaResult, error) {
	var result quotaResult

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	server, err := startAppServer(ctx, codexHome)
	if err != nil {
		return result, err
	}
	defer server.close()

	data, err := server.call(ctx, "account/read", map[string]any{"refreshToken": false})
	if err != nil {
		return result, err
	}
	var account accountResult
	if err := json.Unmarshal(data, &account); err != nil {
		return result, err
	}
	if account.Account != nil {
		result.Email = account.Account.Email
	}

	data, err = server.call(ctx, "account/rateLimits/read", nil)
	if err != nil {
		return result, err
	}

	if err := json.Unmarshal(data, &result); err != nil {
		return result, err
	}

	return result, nil
}

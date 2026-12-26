package api

import (
	"math"
	"testing"
	"time"
)

func TestPlanAllowsOverages(t *testing.T) {
	if PlanAllowsOverages(90) {
		t.Fatalf("expected internal plan to disallow overages")
	}
	if !PlanAllowsOverages(2) {
		t.Fatalf("expected developer plan to allow overages")
	}
}

func TestCalculateUsageCostReportBasic(t *testing.T) {
	plan := SubscriptionInfo{
		ID:       2,
		PlanName: "Developer",
	}
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC)
	rows := []UsageHistory{
		{
			Timestamp: start.Format(time.RFC3339),
			Domain:    "api-base-mainnet.n.dwellir.com",
			Responses: 1_000_000,
			Requests:  1_000_000,
		},
	}

	report := CalculateUsageCostReport(
		plan,
		25_000_000,
		nil,
		nil,
		start,
		end,
		rows,
		rows,
	)

	if !report.Supported {
		t.Fatalf("expected report to be supported")
	}
	if report.TotalCost <= 0 {
		t.Fatalf("expected positive cost, got %f", report.TotalCost)
	}
	if len(report.ByDomain) != 1 {
		t.Fatalf("expected one domain breakdown row, got %d", len(report.ByDomain))
	}
}

func TestCalculateUsageCostReportAllowance(t *testing.T) {
	const quota = 25_000_000
	day := func(month time.Month, d int) time.Time {
		return time.Date(2026, month, d, 0, 0, 0, 0, time.UTC)
	}
	usage := func(ts time.Time, responses int) UsageHistory {
		return UsageHistory{Timestamp: ts.Format(time.RFC3339), Domain: "a.n.dwellir.com", Responses: responses}
	}
	type segment struct {
		cost              float64
		costType          CostType
		includedRemaining int
	}

	tests := []struct {
		name       string
		start, end time.Time
		prior      int
		window     []UsageHistory
		filtered   []UsageHistory // Defaults to window.
		want       []segment
	}{
		{
			name:  "5M after exhausted allowance",
			start: day(2, 6), end: day(2, 7),
			prior:  quota,
			window: []UsageHistory{usage(day(2, 6), 5_000_000)},
			want:   []segment{{25, CostOverage, 0}},
		},
		{
			name:  "100K after exhausted allowance",
			start: day(2, 6), end: day(2, 7),
			prior:  quota,
			window: []UsageHistory{usage(day(2, 6), 100_000)},
			want:   []segment{{0.5, CostOverage, 0}},
		},
		{
			name:  "window crosses into overage",
			start: day(2, 6), end: day(2, 7),
			prior:  23_000_000,
			window: []UsageHistory{usage(day(2, 6), 5_000_000)},
			// 2M included at $2/M plus 3M overage at $5/M.
			want: []segment{{19, CostIncludedAndOverage, 2_000_000}},
		},
		{
			name:  "renewal resets allowance",
			start: day(2, 28), end: day(3, 2),
			prior:  quota,
			window: []UsageHistory{usage(day(2, 28), 5_000_000), usage(day(3, 1), 1_000_000)},
			want:   []segment{{25, CostOverage, 0}, {2, CostIncluded, quota}},
		},
		{
			name:  "filter gets its share of the window cost",
			start: day(2, 6), end: day(2, 7),
			prior:    quota,
			window:   []UsageHistory{usage(day(2, 6), 2_000_000), usage(day(2, 6), 3_000_000)},
			filtered: []UsageHistory{usage(day(2, 6), 2_000_000)},
			want:     []segment{{10, CostOverage, 0}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filtered := tt.filtered
			if filtered == nil {
				filtered = tt.window
			}
			report := CalculateUsageCostReport(
				SubscriptionInfo{ID: 2, PlanName: "Developer"},
				quota,
				nil,
				&CurrentSubscriptionWindow{StartDate: "2026-02-01", RenewalDate: "2026-03-01"},
				tt.start,
				tt.end,
				filtered,
				append([]UsageHistory{usage(day(2, 1), tt.prior)}, tt.window...),
			)

			if len(report.Segments) != len(tt.want) {
				t.Fatalf("got segments %+v, want %+v", report.Segments, tt.want)
			}
			total := 0.0
			for i, want := range tt.want {
				got := report.Segments[i]
				if math.Abs(got.Cost-want.cost) > 1e-9 || got.CostType != want.costType ||
					got.IncludedAtStart != want.includedRemaining {
					t.Errorf("segment %d: got %+v, want %+v", i, got, want)
				}
				total += want.cost
			}
			if math.Abs(report.TotalCost-total) > 1e-9 {
				t.Errorf("total cost = %v, want %v", report.TotalCost, total)
			}
		})
	}
}

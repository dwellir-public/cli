//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	costsDomain      = "api-base-mainnet.n.dwellir.com"
	costsOtherDomain = "api-ethereum-mainnet.n.dwellir.com"
)

type costsRow struct {
	Start     time.Time `json:"start_time"`
	Domain    string    `json:"domain"`
	Method    string    `json:"method"`
	KeyID     int       `json:"api_key_id"`
	Responses int       `json:"responses"`
}

type costsQuery struct {
	Start    time.Time `json:"start_time"`
	End      time.Time `json:"end_time"`
	Interval string    `json:"interval"`
	Filter   struct {
		APIKeys []string `json:"api_keys"`
		Domains []string `json:"domains"`
	} `json:"filter"`
}

type costsReport struct {
	TotalResponses int     `json:"total_responses"`
	TotalCost      float64 `json:"total_cost"`
	Segments       []struct {
		TotalResponses    int    `json:"total_responses"`
		CostType          string `json:"cost_type"`
		IncludedRemaining int    `json:"included_remaining"`
	} `json:"segments"`
	ByDomain []struct {
		Group     string  `json:"group"`
		Responses int     `json:"responses"`
		Cost      float64 `json:"cost"`
	} `json:"by_domain"`
}

// costsDates returns a cycle start and a one day window on day 6 of that cycle.
// The cycle starts at most 5 days ago to stay inside the Developer lookback, and
// on day 28 or earlier because AddDate overflows for later days in short months.
func costsDates() (cycle, from, to time.Time) {
	cycle = time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -5)
	for cycle.Day() > 28 {
		cycle = cycle.AddDate(0, 0, 1)
	}
	return cycle, cycle.AddDate(0, 0, 5), cycle.AddDate(0, 0, 6)
}

// marlySourceBucket mirrors Marly's choose_bucket rollup selection so tests catch
// source-table boundary overlap (for example hourly rollups on windows over 24h).
func marlySourceBucket(start, end time.Time) time.Duration {
	span := end.Sub(start)
	if span <= 24*time.Hour {
		return time.Minute
	}
	if span <= 7*24*time.Hour {
		return time.Hour
	}
	if !start.Equal(start.Truncate(24*time.Hour)) || !end.Equal(end.Truncate(24*time.Hour)) {
		return time.Hour
	}
	return 24 * time.Hour
}

func sortCostsQueries(queries []costsQuery) []costsQuery {
	out := slices.Clone(queries)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		if !out[i].End.Equal(out[j].End) {
			return out[i].End.Before(out[j].End)
		}
		if out[i].Interval != out[j].Interval {
			return out[i].Interval < out[j].Interval
		}
		if a, b := strings.Join(out[i].Filter.Domains, ","), strings.Join(out[j].Filter.Domains, ","); a != b {
			return a < b
		}
		return strings.Join(out[i].Filter.APIKeys, ",") < strings.Join(out[j].Filter.APIKeys, ",")
	})
	return out
}

func costsServer(t *testing.T, planID int, cycle time.Time, rows []costsRow) (map[string]string, *[]costsQuery) {
	t.Helper()
	var queries []costsQuery
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v3/user/subscription":
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":"Plan","monthly_quota":25000000}`, planID)
		case "GET /v4/organization/information/outseta":
			_, _ = fmt.Fprintf(w, `{"currentSubscription":{"startDate":%q,"renewalDate":%q}}`,
				cycle.Format(time.RFC3339), cycle.AddDate(0, 1, 0).Format(time.RFC3339))
		case "GET /v4/organization/information/outseta/discount":
			_, _ = io.WriteString(w, `{"applied":false}`)
		case "GET /v4/organization/apikeys":
			_, _ = io.WriteString(w, "["+personalKey+"]")
		case "POST /v4/organization/analytics":
			var query costsQuery
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				t.Errorf("bad analytics request: %v", err)
			}
			queries = append(queries, query)
			sourceBucket := marlySourceBucket(query.Start, query.End)
			groupBucket := map[string]time.Duration{"minute": time.Minute, "hour": time.Hour, "day": 24 * time.Hour}[query.Interval]
			matches := []costsRow{}
			for _, row := range rows {
				sourceTime := row.Start.Truncate(sourceBucket)
				if sourceTime.Before(query.Start) || !sourceTime.Before(query.End) ||
					len(query.Filter.Domains) > 0 && !slices.Contains(query.Filter.Domains, row.Domain) ||
					len(query.Filter.APIKeys) > 0 && !slices.Contains(query.Filter.APIKeys, strconv.Itoa(row.KeyID)) {
					continue
				}
				row.Start = sourceTime.Truncate(groupBucket)
				matches = append(matches, row)
			}
			_ = json.NewEncoder(w).Encode(matches)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	return map[string]string{"DWELLIR_TOKEN": "test-token", "DWELLIR_API_URL": server.URL}, &queries
}

func runCosts(t *testing.T, env map[string]string, from, to time.Time, args ...string) string {
	t.Helper()
	base := []string{"usage", "costs", "--from", from.Format(time.RFC3339), "--to", to.Format(time.RFC3339)}
	res := runCLIWithEnv(t, env, append(base, args...)...)
	if res.exitCode != 0 {
		t.Fatalf("%v: exit %d, %s%s", args, res.exitCode, res.stdout, res.stderr)
	}
	return res.stdout
}

func parseCosts(t *testing.T, raw string) costsReport {
	t.Helper()
	var envelope struct{ Data costsReport }
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("bad JSON: %v\n%s", err, raw)
	}
	return envelope.Data
}

func TestUsageCostsFilterParity(t *testing.T) {
	cycle, from, to := costsDates()
	for _, tc := range []struct {
		responses int
		cost      float64
	}{{5_000_000, 25}, {100_000, 0.5}} {
		// No filter matches the prior usage, so the allowance only looks used up when it is fetched unfiltered.
		env, _ := costsServer(t, 2, cycle, []costsRow{
			{cycle.Add(12 * time.Hour), costsOtherDomain, "eth_call", 43, 25_000_000},
			{from.Add(6 * time.Hour), costsDomain, "eth_getLogs", 42, tc.responses},
		})
		var unfiltered costsReport
		for _, filter := range [][]string{nil, {"--fqdn", costsDomain}, {"--method", "eth_getLogs"}, {"--api-key", "dev"}} {
			got := parseCosts(t, runCosts(t, env, from, to, append(filter, "--json")...))
			if filter == nil {
				unfiltered = got
				if got.TotalCost != tc.cost || got.TotalResponses != tc.responses || len(got.Segments) != 1 ||
					got.Segments[0].IncludedRemaining != 0 || got.Segments[0].CostType != "overage" ||
					len(got.ByDomain) != 1 || got.ByDomain[0].Cost != tc.cost || got.ByDomain[0].Responses != tc.responses {
					t.Fatalf("%d responses: wrong unfiltered report %+v", tc.responses, got)
				}
			}
			if !reflect.DeepEqual(got, unfiltered) {
				t.Errorf("%d responses, %v: got %+v, want %+v", tc.responses, filter, got, unfiltered)
			}
		}
		if tc.responses == 5_000_000 {
			out := runCosts(t, env, from, to, "--human")
			if !strings.Contains(out, "$25.00") || !strings.Contains(out, "overage") {
				t.Errorf("wrong human output: %s", out)
			}
		}
	}
}

func TestUsageCostsRequests(t *testing.T) {
	cycle, from, to := costsDates()
	window := costsQuery{Start: from, End: to, Interval: "hour"}
	filtered := window
	filtered.Filter.Domains = []string{costsDomain}
	prior := costsQuery{Start: cycle, End: from, Interval: "day"}

	for _, tc := range []struct {
		name string
		plan int
		from time.Time
		args []string
		want []costsQuery
	}{
		{"unfiltered", 2, from, nil, []costsQuery{window, prior}},
		{"filtered", 2, from, []string{"--fqdn", costsDomain}, []costsQuery{filtered, window, prior}},
		{"from cycle start", 2, cycle, nil, []costsQuery{{Start: cycle, End: to, Interval: "hour"}}},
		// Plan 90 has no overages, and its lookback is longer than the 24 hours of plan 1.
		{"plan without overages", 90, from, []string{"--fqdn", costsDomain}, []costsQuery{filtered}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, queries := costsServer(t, tc.plan, cycle, nil)
			runCosts(t, env, tc.from, to, append(tc.args, "--json")...)
			if !reflect.DeepEqual(sortCostsQueries(*queries), sortCostsQueries(tc.want)) {
				t.Errorf("got queries %+v, want %+v", *queries, tc.want)
			}
		})
	}
}

func TestUsageCostsMidHourPriorDoesNotOverlapWindow(t *testing.T) {
	cycle, day6, _ := costsDates()
	from := day6.Add(12*time.Hour + 30*time.Minute)
	to := from.Add(time.Hour)
	hourStart := from.Truncate(time.Hour)

	env, queries := costsServer(t, 2, cycle, []costsRow{
		{cycle.Add(12 * time.Hour), costsDomain, "eth_call", 42, 23_500_000},
		{from.Add(-15 * time.Minute), costsDomain, "eth_call", 42, 500_000},
		{from.Add(10 * time.Minute), costsDomain, "eth_call", 42, 1_000_000},
	})

	got := parseCosts(t, runCosts(t, env, from, to, "--interval", "minute", "--json"))
	if got.TotalCost != 2 || got.TotalResponses != 1_000_000 || len(got.Segments) != 1 ||
		got.Segments[0].IncludedRemaining != 1_000_000 || got.Segments[0].CostType != "included" {
		t.Fatalf("mid-hour window double counted prior usage: %+v", got)
	}

	wantQueries := []costsQuery{
		{Start: from, End: to, Interval: "minute"},
		{Start: cycle, End: hourStart, Interval: "day"},
		{Start: hourStart, End: from, Interval: "hour"},
	}
	if !reflect.DeepEqual(sortCostsQueries(*queries), sortCostsQueries(wantQueries)) {
		t.Errorf("got queries %+v, want %+v", *queries, wantQueries)
	}
}

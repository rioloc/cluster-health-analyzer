package processor

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/openshift/cluster-health-analyzer/pkg/test/mocks"
	"github.com/openshift/cluster-health-analyzer/pkg/utils"
)

func TestRestartUsesAllMembersForTemporalMatchers(t *testing.T) {
	claimed := model.LabelSet{"alertname": "A", "tenant": "t1"}
	unclaimed := model.LabelSet{"alertname": "B"}
	other := model.LabelSet{"alertname": "D"}
	watchdog := model.LabelSet{"alertname": "Watchdog", "namespace": "openshift-monitoring"}
	for _, tc := range []struct {
		name          string
		members       []model.LabelSet
		temporalStart int
	}{
		{"claimed first", []model.LabelSet{claimed, unclaimed, other}, 1},
		{"unclaimed first", []model.LabelSet{unclaimed, claimed, other}, 0},
		{"all claimed", []model.LabelSet{claimed, {"alertname": "B", "tenant": "t2"}}, -1},
		{"Watchdog first", []model.LabelSet{watchdog, unclaimed}, -1},
		{"Watchdog last", []model.LabelSet{unclaimed, watchdog}, -1},
	} {
		for _, from := range []string{windowFromStart, windowFromEnd} {
			t.Run(tc.name+"/"+from, func(t *testing.T) {
				rules := newPriorityRules(t,
					`{"priority":0,"strategies":[{"match":{"allOf":["tenant"]},"within":"24h","from":"start"}]}`,
					`{"priority":100,"strategies":[{"match":{},"within":"15m","from":"`+from+`"}]}`)
				origin := time.Date(2024, 7, 1, 10, 0, 0, 0, time.UTC)
				start := model.TimeFromUnixNano(origin.UnixNano())
				now := origin.Add(10 * time.Minute)
				var observations, mappings []utils.RelativeInterval
				// Fixture ends are exclusive; the last sample is at minute 10.
				for n, labels := range tc.members {
					observations = append(observations, utils.RelativeInterval{Labels: maps.Clone(labels), Start: n, End: 11})
					mappings = append(mappings, utils.RelativeInterval{
						Labels: model.LabelSet{"group_id": "ID-1", "src_alertname": labels["alertname"]}, Start: n, End: 11,
					})
				}
				ctrl := gomock.NewController(t)
				loader := mocks.NewMockPrometheusLoader(ctrl)
				am := mocks.NewMockAlertManagerLoader(ctrl)
				p := &processor{loader: loader, amLoader: am, rulesSource: func() *RulesSnapshot { return rules }}
				loader.EXPECT().LoadAlertsRange(gomock.Any(), origin, now, time.Minute).
					Return(utils.RelativeIntervalsToRangeVectors(observations, start, time.Minute), nil)
				loader.EXPECT().LoadVectorRange(gomock.Any(), ClusterHealthComponentsMap, origin, now, time.Minute).
					Return(utils.RelativeIntervalsToRangeVectors(mappings, start, time.Minute), nil)
				require.NoError(t, p.InitGroupsCollection(context.Background(), origin, now, time.Minute))
				gc := p.groupsCollection
				require.Len(t, gc.assignments, len(tc.members), "each member must have an unambiguous recovered assignment")
				var temporal []*GroupMatcher
				for _, g := range gc.Groups {
					if g.strategy.operator == "" {
						temporal = append(temporal, g)
					}
				}
				var reference model.Time
				if tc.temporalStart < 0 {
					require.Empty(t, temporal, "claims and the incident-wide Watchdog safeguard must still apply")
				} else {
					require.Len(t, temporal, 1, "eligible members must seed the strategy exactly once")
					require.Equal(t, "ID-1", temporal[0].RootGroupID)
					reference = start.Add(time.Duration(tc.temporalStart) * time.Minute)
					require.Equal(t, reference, temporal[0].Start, "a later member must not backdate its matcher to the first member")
					if from == windowFromEnd {
						reference = start.Add(10 * time.Minute)
					}
					require.Equal(t, reference, temporal[0].referenceTime(), "recovery must use historical times, not restart time")
				}

				for poll := 1; poll <= 2; poll++ {
					batch := make([]model.LabelSet, 0, len(tc.members)+1)
					for _, labels := range tc.members {
						batch = append(batch, maps.Clone(labels))
					}
					if poll == 2 {
						batch = append(batch, model.LabelSet{"alertname": "C"})
					}
					at := now.Add(time.Duration(poll) * time.Minute)
					loader.EXPECT().LoadQuery(gomock.Any(), `ALERTS{alertstate="firing"}`, at).Return(batch, nil)
					am.EXPECT().SilencedAlerts().Return(nil, nil)
					got, err := p.loadAlerts(context.Background(), at)
					require.NoError(t, err)
					for _, alert := range got {
						if alert["alertname"] == "C" && tc.temporalStart < 0 {
							require.NotEqual(t, model.LabelValue("ID-1"), alert["group_id"])
						} else {
							require.Equal(t, model.LabelValue("ID-1"), alert["group_id"])
						}
					}
					if poll == 1 && tc.temporalStart >= 0 {
						require.Equal(t, reference, temporal[0].referenceTime(), "live forced-root lookups must not reset reconstructed windows")
						boundary := reference.Add(15 * time.Minute)
						probe := Interval{Metric: model.LabelSet{"alertname": "C"}, Start: boundary, End: boundary}
						require.Same(t, temporal[0], gc.bestMatch(probe, "ID-1"))
						probe.Start = boundary.Add(time.Millisecond)
						require.Nil(t, gc.bestMatch(probe, "ID-1"), "the window must still expire")
					}
				}
				if tc.temporalStart >= 0 {
					expired := temporal[0].referenceTime().Add(temporal[0].strategy.Retention + time.Millisecond)
					gc.PruneGroups(expired.Time())
					gc.forcedRoot("ID-1", Interval{Metric: unclaimed, Start: expired, End: expired})
					for _, g := range gc.Groups {
						require.NotEmpty(t, g.strategy.operator, "live root reuse must not recreate pruned temporal matchers")
					}
				}
			})
		}
	}
}

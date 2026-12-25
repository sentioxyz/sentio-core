package protojson

import (
	"testing"

	"sentioxyz/sentio-core/service/common/protos"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Stored documents outlive the messages they were written with. Unmarshal must read
// one written before a field was removed: the key the message no longer has is
// skipped, and everything the message still has is kept.
func TestUnmarshalSkipsRemovedFields(t *testing.T) {
	// A segmentation query stored while cohorts existed. cohortsId and cohortsQuery
	// are gone from the message; the COHORTS resource type and the IN_COHORTS
	// operator are kept so that the query is still recognised and rejected.
	stored := `{
		"resource": {
			"name": "Transfer",
			"type": "COHORTS",
			"cohortsId": "whales",
			"cohortsQuery": {
				"joinOperator": "OR",
				"groups": [{"filters": [{"symbol": true, "name": "Transfer", "aggregation": {"total": {}, "operator": "GT"}}]}],
				"name": "whales"
			}
		},
		"id": "a",
		"aggregation": {"unique": {}},
		"selectorExpr": {
			"selector": {"key": "distinct_id", "operator": "IN_COHORTS", "value": [{"stringValue": "whales"}]}
		},
		"groupBy": ["chain"]
	}`

	query := &protos.SegmentationQuery{}
	require.NoError(t, Unmarshal([]byte(stored), query))
	assert.Equal(t, "Transfer", query.GetResource().GetName())
	assert.Equal(t, protos.SegmentationQuery_COHORTS, query.GetResource().GetType())
	assert.Equal(t, "a", query.GetId())
	assert.NotNil(t, query.GetAggregation().GetUnique())
	assert.Equal(t, protos.Selector_IN_COHORTS, query.GetSelectorExpr().GetSelector().GetOperator())
	assert.Equal(t, "whales", query.GetSelectorExpr().GetSelector().GetValue()[0].GetStringValue())
	assert.Equal(t, []string{"chain"}, query.GetGroupBy())

	written, err := Marshal(query)
	require.NoError(t, err)
	assert.NotContains(t, string(written), "cohortsId")
	assert.NotContains(t, string(written), "cohortsQuery")
	assert.Contains(t, string(written), `"COHORTS"`)
	assert.Contains(t, string(written), `"IN_COHORTS"`)

	reread := &protos.SegmentationQuery{}
	require.NoError(t, Unmarshal(written, reread))
	assert.Equal(t, query.String(), reread.String())
}

// An enum name the message does not have is skipped as well, so the field reads as
// its default. That is why a value that tells stored documents apart has to stay in
// the enum when what it stood for is removed.
func TestUnmarshalSkipsUnknownEnumNames(t *testing.T) {
	query := &protos.SegmentationQuery{}
	require.NoError(t, Unmarshal([]byte(`{"resource": {"name": "Transfer", "type": "NO_SUCH_TYPE"}, "id": "a"}`), query))
	assert.Equal(t, protos.SegmentationQuery_EVENTS, query.GetResource().GetType())
	assert.Equal(t, "Transfer", query.GetResource().GetName())
	assert.Equal(t, "a", query.GetId())
}

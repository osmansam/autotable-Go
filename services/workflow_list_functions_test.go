package services

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestWorkflowListFunctions(t *testing.T) {
	owner := primitive.NewObjectID()
	payload := workflowExecutionPayload{StepOutputs: map[string]interface{}{
		"rows": map[string]interface{}{"data": []interface{}{
			map[string]interface{}{"key": "a", "owner": owner.Hex(), "text": "{{record.secret}}"},
			map[string]interface{}{"key": "b", "owner": "other"},
			map[string]interface{}{"key": "c", "owner": "page"},
			map[string]interface{}{"owner": "none"},
		}},
		"blocks": map[string]interface{}{"items": []bson.M{{"_id": owner, "id": "one", "nav": bson.M{"label": "c"}}, {"_id": primitive.NewObjectID(), "nav": bson.M{"label": nil}}}},
		"text":   "not a list",
	}, Record: map[string]interface{}{"secret": "leaked"}}
	rows := payload.StepOutputs["rows"].(map[string]interface{})["data"].([]interface{})
	for template, want := range map[string]interface{}{
		// Object IDs match their text form, and stored text is never evaluated.
		`{{filterAny(steps.rows.data,"owner",pluck(steps.blocks.items,"_id"))}}`: []interface{}{rows[0]},
		// An item matching several pairs appears once, in the original order.
		`{{filterAny(steps.rows.data,"key",array("c","a"),"owner",array("page"))}}`: []interface{}{rows[0], rows[2]},
		`{{filterAny(steps.rows.data,"key",pluck(steps.blocks.items,"nav.label"))}}`: []interface{}{rows[2]},
		`{{filterAny(steps.rows.data,"key",pluck(steps.missing.items,"id"))}}`:       []interface{}{},
		`{{pluck(steps.blocks.items,"id")}}`:                                         []interface{}{"one"},
		`{{default(filterAny(steps.missing.data,"key",array("a")),array())}}`:        []interface{}{},
		`{{default(pluck(steps.text,"id"),null)}}`:                                   nil,
		`{{length(keyBy(steps.rows.missing,"id"))}}`:                                 0,
	} {
		if got := resolveWorkflowTemplates(template, payload); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", template, got, want)
		}
	}
	keyed := resolveWorkflowTemplates(`{{keyBy(steps.named,"id")}}`, workflowExecutionPayload{StepOutputs: map[string]interface{}{"named": []interface{}{
		map[string]interface{}{"id": "x", "n": 1}, map[string]interface{}{"id": "y"}, map[string]interface{}{"id": "x", "n": 2},
	}}})
	if want := (map[string]interface{}{"x": map[string]interface{}{"id": "x", "n": 2}, "y": map[string]interface{}{"id": "y"}}); !reflect.DeepEqual(keyed, want) {
		t.Errorf("keyBy = %#v, want %#v", keyed, want)
	}
	for _, invalid := range []string{`pluck(steps.rows.data)`, `filterAny(steps.rows.data,"key")`, `filterAny(steps.rows.data,"key","a")`, `keyBy(steps.rows.data,"key")`} {
		if value, ok := workflowTemplateValue(invalid, payload); ok {
			t.Errorf("%s resolved to %#v", invalid, value)
		}
	}
}

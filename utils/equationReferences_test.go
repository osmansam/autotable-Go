package utils

import (
	"math"
	"reflect"
	"testing"

	"github.com/osmansam/autotableGo/models"
)

func TestParseEquationReferences(t *testing.T) {
	got, err := ParseEquationReferences("-(quantity * product.price) + quantity / 2")
	want := []EquationReference{{Field: "quantity"}, {Object: "product", Field: "price"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("references = %v, %v", got, err)
	}
	for _, equation := range []string{"", "quantity *", "a % b", "a > b", "f(a)", `"text"`, "a.b.c", "!a", "a[0]"} {
		if _, err := ParseEquationReferences(equation); err == nil {
			t.Errorf("%q was accepted", equation)
		}
	}
}

func TestOrderEquationFields(t *testing.T) {
	names := func(fields []models.Field) (out []string) {
		for _, field := range fields {
			out = append(out, field.Name)
		}
		return out
	}
	ordered, circular := OrderEquationFields([]models.Field{{Name: "total", Equation: "net + tax"}, {Name: "price"}, {Name: "tax", Equation: "net / 5"}, {Name: "net", Equation: "price * 2"}})
	if got := names(ordered); circular != "" || !reflect.DeepEqual(got, []string{"net", "tax", "total"}) {
		t.Fatalf("order = %v, circular = %q", got, circular)
	}
	ordered, circular = OrderEquationFields([]models.Field{{Name: "a", Equation: "b"}, {Name: "b", Equation: "a"}})
	if circular == "" || len(ordered) != 2 {
		t.Fatalf("circle not reported: %v", ordered)
	}
}

func TestEvaluateEquationSigns(t *testing.T) {
	got, err := EvaluateEquation("-a * +b", map[string]interface{}{"a": 2, "b": 3})
	if err != nil || got != float64(-6) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestEvaluateEquationDropsTinyLeftovers(t *testing.T) {
	data := map[string]interface{}{"net": 1766, "paid": 2119.2, "million": 1000000.1, "small": 1e-12, "id": 9007199254740991.0}
	for equation, want := range map[string]float64{
		"net * 0.2":              353.2,
		"net + net * 0.2 - paid": 0,
		"0.3 - 0.1 - 0.2":        0,
		"0.1 + 0.2":              0.3,
		"million - 1000000":      0.1,
		"1.1 * 1.1":              1.21,
		// Real precision stays.
		"1 / 8":       0.125,
		"1 / 3":       0.333333333333333,
		"small * 2.5": 2.5e-12,
		"small + 0":   1e-12,
		"id + 0":      9007199254740991,
	} {
		got, err := EvaluateEquation(equation, data)
		if err != nil || got != want {
			t.Errorf("%s = %v (%v), want %v", equation, got, err, want)
		}
		if value, ok := got.(float64); ok && value == 0 && math.Signbit(value) {
			t.Errorf("%s gives -0", equation)
		}
	}
}

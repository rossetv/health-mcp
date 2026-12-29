package store

import (
	"context"
	"testing"

	"github.com/rossetv/health-mcp/internal/model"
)

func TestAResultUnderAnotherCodeIsAnotherTest(t *testing.T) {
	h := newHarness(t)
	protein := func(codes ...string) model.BloodTest {
		test := model.BloodTest{Date: "2026-03-01"}
		for _, code := range codes {
			test.Results = append(test.Results, model.Result{Name: "Protein", LOINC: code, Text: "Negative"})
		}
		return test
	}
	for _, step := range []struct {
		codes   []string
		existed bool
	}{
		{[]string{"5804-0"}, false},
		{[]string{"2885-2"}, false},
		{[]string{""}, true},
		{[]string{"5804-0", "2885-2"}, false},
		{[]string{"2885-2", ""}, true},
		{[]string{"5804-0", "5804-0"}, false},
	} {
		_, existed, err := h.s.SaveBloodTest(context.Background(), protein(step.codes...))
		h.ok(err)
		if existed != step.existed {
			t.Errorf("codes %q: there already %v", step.codes, existed)
		}
	}
}

func TestAResultReadOtherwiseIsAnotherTest(t *testing.T) {
	h := newHarness(t)
	seven := 7.0
	number := model.Result{Name: "Zinc", Value: &seven, Unit: "mg/L"}
	word := model.Result{Name: "Nitrite", Text: "Negative"}
	otherName, otherUnit, otherWord := number, number, word
	otherName.Name, otherUnit.Unit, otherWord.Text = "Copper", "g/L", "Positive"
	for i, results := range [][]model.Result{{number}, {otherName}, {otherUnit}, {word}, {otherWord}} {
		_, existed, err := h.s.SaveBloodTest(context.Background(), model.BloodTest{Date: "2026-03-01", Results: results})
		h.ok(err)
		if existed {
			t.Errorf("row %d was taken for an earlier one", i)
		}
	}
}

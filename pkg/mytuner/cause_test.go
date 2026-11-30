package mytuner

import "testing"

func TestLinkCauses(t *testing.T) {
	out := NewReport("8.4", []Advice{
		{ID: "innodb.buffer-pool-smaller-than-data", Level: Warn, Change: &Fix{Kind: FixSetting, Setting: "innodb_buffer_pool_size"}},
		{ID: "innodb.read-efficiency-low", Level: Warn, Change: &Fix{Kind: FixSetting}},
	}).Advice
	if out[1].Cause != "innodb.buffer-pool-smaller-than-data" || out[1].Change != nil {
		t.Errorf("read efficiency: cause %q, change %v", out[1].Cause, out[1].Change)
	}
	if out[0].Cause != "" || out[0].Change == nil {
		t.Errorf("the cause finding changed")
	}
	alone := LinkCauses([]Advice{{ID: "innodb.read-efficiency-low", Level: Warn}})
	if alone[0].Cause != "" {
		t.Errorf("cause set although the root finding is absent")
	}
}

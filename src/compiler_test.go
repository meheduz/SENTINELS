package main

import "testing"

func TestAgeBandWordOrder(t *testing.T) {
	for in, want := range map[string]string{
		"the customer is in the 18-25 age band": "18-25", "the customer is in the 60+ age group": "60+",
		"the customer is aged 46-59": "46-59", "the customer is aged 60 ormore": "60+",
		"the amount is 18 ormore": "",
	} {
		if got := ageBand(in); got != want {
			t.Errorf("ageBand(%q) = %q; want %q", in, got, want)
		}
	}
}

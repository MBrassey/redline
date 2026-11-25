package hw

import "testing"

func TestParseNvidiaSMI(t *testing.T) {
	gs := parseNvidiaSMI("NVIDIA A10G, 23028, 300.00\nNVIDIA A10G, 23028, 300.00\nTesla T4, 15360, [N/A]\n")
	if len(gs) != 3 || gs[0].Watts != 300 || gs[2].Watts != 0 || gs[2].VRAMGB != 15 {
		t.Fatalf("parsed %+v", gs)
	}
}

func TestCudaDrivesOnlyNVIDIA(t *testing.T) {
	gs := usable([]GPU{{Vendor: "nvidia", VRAMGB: 24}, {Vendor: "amd", VRAMGB: 16}, {Vendor: "nvidia", VRAMGB: 2}})
	if len(gs) != 1 || gs[0].VRAMGB != 24 {
		t.Fatalf("usable = %+v", gs)
	}
	if gs := usable([]GPU{{Vendor: "amd", VRAMGB: 16}}); len(gs) != 1 {
		t.Fatalf("AMD alone was dropped: %+v", gs)
	}
}

package measure

import (
	"os"
	"testing"
)

func TestConcurrentPeakAndCumulativeCPU(t *testing.T) {
	var tree Tree
	if u := tree.Usage(); u.PeakRSSMB != nil || u.Samples != 0 {
		t.Fatal(u)
	}
	tree.observe(12<<20, map[identity]float64{{1, 1}: 1, {2, 2}: 2}, 1)
	tree.observe(0, nil, 1) // transient read failure
	tree.observe(10<<20, map[identity]float64{{1, 1}: 2, {2, 2}: 3}, 1)
	tree.observe(8<<20, map[identity]float64{{1, 1}: 3, {2, 3}: 1}, 1)
	u := tree.Usage()
	if u.PeakRSSMB == nil || *u.PeakRSSMB != 12 || u.CPUSeconds != 7 || tree.childCPU != 4 || u.Samples != 3 {
		t.Fatal(u)
	}
}

func TestSamplesLocalProcess(t *testing.T) {
	var tree Tree
	tree.Sample(os.Getpid())
	if u := tree.Usage(); u.PeakRSSMB == nil || *u.PeakRSSMB <= 0 || u.Samples != 1 {
		t.Fatal(u)
	}
}

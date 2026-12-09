package subconscious

import (
	"math"
	"math/rand/v2"
	"testing"
)

func TestBootstrapPredictiveRetainsBetweenGroupSpread(t *testing.T) {
	groups := [][]float64{make([]float64, 10000), make([]float64, 10000)}
	for j := range groups[0] {
		groups[0][j], groups[1][j] = 1+float64(j)/10000, 10+float64(j)/10000
	}
	boot := bayesianBootstrap{rng: rand.New(rand.NewPCG(8, 8))}
	draws := boot.predictive(groups)
	mean, second := 0.0, 0.0
	for j, value := range draws {
		if value != groups[0][j] && value != groups[1][j] {
			t.Fatal("predictive draw lost its outer-draw pairing")
		}
		value -= float64(j) / 10000
		mean += value / float64(len(draws))
		second += value * value / float64(len(draws))
	}
	if math.Abs(mean-5.5) > 0.15 || math.Abs(second-mean*mean-20.25) > 0.15 {
		t.Fatalf("new-group prediction shrank to a population mean: mean %.4f variance %.4f", mean, second-mean*mean)
	}
}

package annotation

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestEyesDisagree(t *testing.T) {
	f := func(v float32) pgtype.Float4 { return pgtype.Float4{Float32: v, Valid: true} }
	none := pgtype.Float4{}
	tests := []struct {
		name             string
		masks, keypoints pgtype.Float4
		want             bool
	}{
		{"not compared", none, none, false},
		{"agree", f(0.95), f(0.01), false},
		{"masks barely overlap", f(0.5), f(0.01), true},
		{"masks without keypoints", f(0.8), none, false},
		{"keypoints 100 px apart in 1920", f(0.9), f(100.0 / 1920), true},
		{"keypoints 40 px apart in 1920", none, f(40.0 / 1920), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EyesDisagree(tt.masks, tt.keypoints); got != tt.want {
				t.Errorf("EyesDisagree = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDrifted(t *testing.T) {
	prev := Rect{X: 0.1, Y: 0.1, W: 0.2, H: 0.2}
	tests := []struct {
		name string
		next Rect
		want bool
	}{
		{"same box", prev, false},
		{"shifted, IoU 0.54", Rect{X: 0.16, Y: 0.1, W: 0.2, H: 0.2}, false},
		{"shifted, IoU 0.48", Rect{X: 0.17, Y: 0.1, W: 0.2, H: 0.2}, true},
		{"disjoint", Rect{X: 0.6, Y: 0.6, W: 0.2, H: 0.2}, true},
		{"grew 1.45x", Rect{X: 0.1, Y: 0.1, W: 0.29, H: 0.2}, false},
		{"grew 1.55x", Rect{X: 0.1, Y: 0.1, W: 0.31, H: 0.2}, true},
		{"shrank to 0.7x", Rect{X: 0.1, Y: 0.1, W: 0.14, H: 0.2}, false},
		{"shrank to 0.65x", Rect{X: 0.1, Y: 0.1, W: 0.13, H: 0.2}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Drifted(prev, tt.next); got != tt.want {
				t.Errorf("Drifted = %v, want %v", got, tt.want)
			}
		})
	}
}

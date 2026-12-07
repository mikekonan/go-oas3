package bound31

import "testing"

// OpenAPI 3.1 writes an exclusive bound as a number in exclusiveMinimum or
// exclusiveMaximum. The bound itself must fail and the value next to it must pass.
func TestExclusiveBound31(t *testing.T) {
	tests := []struct {
		name    string
		parcel  Parcel
		wantErr bool
	}{
		{name: "inside", parcel: Parcel{Weight: 0.6, Count: 9}},
		{name: "weight on the bound", parcel: Parcel{Weight: 0.5, Count: 9}, wantErr: true},
		{name: "count on the bound", parcel: Parcel{Weight: 0.6, Count: 10}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parcel.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() = %v, want error: %v", err, tt.wantErr)
			}
		})
	}
}

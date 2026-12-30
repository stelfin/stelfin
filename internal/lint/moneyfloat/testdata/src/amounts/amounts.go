package amounts

import (
	"encoding/json"
	"io"
	num "strconv"
)

var (
	balance     float64 // want "floating-point type"
	fee         = 1.5   // want "floating-point value"
	amount      int64
	temperature float64 //money:float-ok sampling temperature
)

type Line struct {
	Amount float32 // want "floating-point type"
}

func parse(s string) {
	_, _ = num.ParseFloat(s, 64) // want "strconv.ParseFloat"
	_, _ = num.ParseInt(s, 10, 64)
	_, _ = num.ParseFloat(s, 64) //money:float-ok retry delay
	x := 2.5                     // want "floating-point value"
	_ = x
}

func decode(r io.Reader, conditional bool) {
	var payload struct{ Rows []map[string]any }
	var typed struct{ Amount string }
	_ = json.NewDecoder(r).Decode(&typed)
	_ = json.NewDecoder(r).Decode(&payload) // want "call UseNumber"

	d := json.NewDecoder(r)
	other := json.NewDecoder(r)
	other.UseNumber()
	_ = d.Decode(&payload) // want "call UseNumber"
	if conditional {
		d.UseNumber()
	}
	_ = d.Decode(&payload) // want "call UseNumber"
	d.UseNumber()
	_ = d.Decode(&payload)
	_ = other.Decode(&payload)
}

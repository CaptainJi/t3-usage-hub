package provider

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// flexFloat accepts a JSON number or a quoted numeric string.
type flexFloat struct {
	Value float64
	Set   bool
}

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		f.Set = false
		return nil
	}
	if strings.HasPrefix(s, "\"") {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
		if s == "" {
			f.Set = false
			return nil
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("invalid number %q", s)
	}
	f.Value, f.Set = v, true
	return nil
}

// flexInt accepts a JSON integer or a quoted numeric string. Integral values
// encoded in scientific notation (for example 1.79e12) are tolerated.
type flexInt struct {
	Value int64
	Set   bool
}

func (f *flexInt) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		f.Set = false
		return nil
	}
	if strings.HasPrefix(s, "\"") {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
		if s == "" {
			f.Set = false
			return nil
		}
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		f.Value, f.Set = v, true
		return nil
	}
	fl, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(fl) || math.IsInf(fl, 0) || fl != math.Trunc(fl) || math.Abs(fl) > 1<<53 {
		return fmt.Errorf("invalid integer %q", s)
	}
	f.Value, f.Set = int64(fl), true
	return nil
}

// percentField stores a percentage that may arrive as "8%", "8", 8 or null.
// Parsing is deferred so callers can ignore the value when a window is
// reported as unlimited.
type percentField struct {
	Raw string
	Set bool
}

func (p *percentField) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		p.Set = false
		return nil
	}
	if strings.HasPrefix(s, "\"") {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
	}
	if s == "" {
		p.Set = false
		return nil
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	if s == "" {
		p.Set = false
		return nil
	}
	p.Raw, p.Set = s, true
	return nil
}

func (p percentField) Value() (float64, error) {
	v, err := strconv.ParseFloat(p.Raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid percentage %q", p.Raw+"%")
	}
	return v, nil
}

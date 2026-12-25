package media

import "testing"

func FuzzValidateSVG(f *testing.F) {
	seeds := [][]byte{
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><style>@import "x";</style></svg>`),
		[]byte(`<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY xxe "x">]><svg/>`),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><use href="&#106;avascript:alert(1)"/></svg>`),
		[]byte{},
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		_ = ValidateSVG(data)
	})
}

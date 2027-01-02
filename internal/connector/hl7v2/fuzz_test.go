package hl7v2

import "testing"

func FuzzParseER7(f *testing.F) {
	f.Add([]byte("MSH|^~\\&|APP|FAC|RECV|RFAC|20270102||ADT^A01|1|P|2.5\rPID|||123||Doe^John||19900101\rPV1||I|ICU\rORC|NW|O1|F1\rOBX|1|NM|GLU||120"))
	f.Add([]byte("MSH;^~\\&;A;B;C;D;2027||ORM^O01;2;P;2.5\nNTE|1|L|note"))
	f.Add([]byte("MSH|^~\\|\x00bad"))
	f.Add([]byte("MSH|^~\\&|"))
	salt := []byte("0123456789abcdef0123456789abcdef")

	f.Fuzz(func(t *testing.T, data []byte) {
		res, err := ScrubAndExtract(data, salt)
		if err != nil {
			return
		}
		if res.Facts.MSH.Type == "" && len(res.Facts.Segments) == 0 {
			t.Fatal("valid ScrubAndExtract produced empty metadata")
		}
	})
}

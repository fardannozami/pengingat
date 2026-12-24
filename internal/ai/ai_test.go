package ai

import "testing"

func TestParseDropsInvalidItems(t *testing.T) {
	r, err := parse("```json\n" + `{"items":[
	 {"kind":"reminder","title":"Perpanjang SIM","date":"2027-03-12","freq":"yearly","every":5},
	 {"kind":"reminder","title":"Tanggal ngawur","date":"2027-02-31"},
	 {"kind":"reminder","title":"Jam ngawur","date":"2027-02-01","time":"25:00"},
	 {"kind":"hapus_semua","title":"x"},
	 {"kind":"oil","title":"Beat","km":12000}]}` + "\n```")
	if err != nil || len(r.Items) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if r.Items[0].Every != 5 || r.Items[1].IntervalKM != 2000 {
		t.Fatalf("%+v", r.Items)
	}
	if _, err := parse("maaf, tidak bisa"); err != ErrReply {
		t.Fatal(err)
	}
}

package syncer

import (
	"path/filepath"
	"testing"
)

func TestNormalizeRelativePath(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{input: "docs\\report.txt", want: filepath.ToSlash("docs\\report.txt")},
		{input: "./docs/report.txt", want: "docs/report.txt"},
		{input: "folder/../report.txt", want: "report.txt"},
		{input: "../outside.txt", wantErr: true},
		{input: "C:/outside.txt", wantErr: true},
		{input: "/outside.txt", wantErr: true},
		{input: "a:b.txt", want: "a:b.txt", wantErr: filepath.Separator == '\\'},
		{input: "", wantErr: true},
	}
	for _, test := range tests {
		got, err := NormalizeRelativePath(test.input)
		if (err != nil) != test.wantErr {
			t.Fatalf("NormalizeRelativePath(%q) error = %v, wantErr %v", test.input, err, test.wantErr)
		}
		if err == nil && got != test.want {
			t.Fatalf("NormalizeRelativePath(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

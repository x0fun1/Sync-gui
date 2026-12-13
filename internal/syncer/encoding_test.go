package syncer

import (
	"errors"
	"testing"

	"github.com/rclone/rclone/lib/encoder"
)

const (
	windowsNames = encoder.Base | encoder.EncodeWin | encoder.EncodeBackSlash | encoder.EncodeCtl | encoder.EncodeRightSpace | encoder.EncodeRightPeriod | encoder.EncodeInvalidUtf8
	macNames     = encoder.Base | encoder.EncodeInvalidUtf8
)

func TestRclonePlatformNames(t *testing.T) {
	for _, tc := range []struct{ windows, standard string }{
		{"目录：一/报告？.txt", "目录:一/报告?.txt"},
		{"＜甲＞＊｜＂＼.txt", `<甲>*|"\.txt`},
		{"论文、资料，完整版.pdf", "论文、资料，完整版.pdf"},
		{"Test：1.jpg", "Test:1.jpg"},
		{"Test‛：1.jpg", "Test：1.jpg"},
		{"hello．/world␠", "hello./world "},
		{"a／b.txt", "a／b.txt"},
		{"空 格/😺.txt", "空 格/😺.txt"},
	} {
		key, err := convertPath(tc.windows, windowsNames, true)
		if err != nil || key != tc.standard {
			t.Errorf("Windows %q -> %q, want %q: %v", tc.windows, key, tc.standard, err)
			continue
		}
		native, err := convertPath(key, windowsNames, false)
		if err != nil || native != tc.windows {
			t.Errorf("back to Windows %q -> %q: %v", key, native, err)
		}
		mac, err := convertPath(key, macNames, false)
		if err != nil {
			t.Errorf("macOS %q: %v", key, err)
			continue
		}
		if again, err := convertPath(mac, macNames, true); err != nil || again != key {
			t.Errorf("macOS %q -> %q, want %q: %v", mac, again, key, err)
		}
	}
}

func TestRefuseAmbiguousEncoding(t *testing.T) {
	for _, name := range []string{"..", "../escape", "a/../file", "a/./file", "/absolute", "duplicate//slash", "trailing/", "file\x00name", "invalid\xff"} {
		for _, encode := range []bool{true, false} {
			if _, err := convertPath(name, windowsNames, encode); !errors.Is(err, ErrPathEncoding) {
				t.Errorf("%q accepted, encode=%v", name, encode)
			}
		}
	}
	for _, name := range []string{"x:stream", "a?b", "a\\b", "x.", "file ", "quoted‛X"} {
		if _, err := convertPath(name, windowsNames, true); !errors.Is(err, ErrPathEncoding) {
			t.Errorf("lossy native name %q accepted", name)
		}
	}
}

func BenchmarkRclonePath(b *testing.B) {
	for _, key := range []string{"docs/notes/2026/report.txt", "论文/参考文献/课程资料.pdf", "论文：新/报告？.pdf"} {
		b.Run(key, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := RclonePath(key); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

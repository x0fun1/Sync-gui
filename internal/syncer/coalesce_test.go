package syncer

import (
	"reflect"
	"testing"
)

func TestCoalesceKeepsLatestEventPerPath(t *testing.T) {
	got := Coalesce([]Change{
		{Path: "docs/report.txt", Kind: ChangeUpsert},
		{Path: "docs\\report.txt", Kind: ChangeDelete},
		{Path: "docs/report.txt", Kind: ChangeUpsert},
	})
	want := []Change{{Path: "docs/report.txt", Kind: ChangeUpsert}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Coalesce() = %#v, want %#v", got, want)
	}
}

func TestCoalesceDirectoryRescanSupersedesDescendants(t *testing.T) {
	got := Coalesce([]Change{
		{Path: "docs/a.txt", Kind: ChangeUpsert},
		{Path: "docs/sub/b.txt", Kind: ChangeDelete},
		{Path: "docs", Kind: ChangeRescan, IsDir: true},
		{Path: "photos/a.jpg", Kind: ChangeUpsert},
	})
	want := []Change{
		{Path: "docs", Kind: ChangeRescan, IsDir: true},
		{Path: "photos/a.jpg", Kind: ChangeUpsert},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Coalesce() = %#v, want %#v", got, want)
	}
}

func TestCoalesceDirectoryDeleteSupersedesDescendants(t *testing.T) {
	got := Coalesce([]Change{
		{Path: "cache/item.dat", Kind: ChangeDelete},
		{Path: "cache", Kind: ChangeDelete, IsDir: true},
	})
	want := []Change{{Path: "cache", Kind: ChangeDelete, IsDir: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Coalesce() = %#v, want %#v", got, want)
	}
}

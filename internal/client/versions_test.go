package client

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestVersions(t *testing.T) {
	c, ctx := newClient(t), t.Context()
	if s, err := c.GetBucketVersioning(ctx, "photos"); err != nil || s != "" {
		t.Fatalf("versioning of a new bucket: got %q (%v)", s, err)
	}
	putString(t, c, "a", "old", PutOptions{})
	if err := c.PutBucketVersioning(ctx, "photos", "Enabled"); err != nil {
		t.Fatal(err)
	}
	if s, err := c.GetBucketVersioning(ctx, "photos"); err != nil || s != "Enabled" {
		t.Fatalf("versioning after the PUT: got %q (%v)", s, err)
	}
	w, err := c.PutObject(ctx, "photos", "a", strings.NewReader("new"), 3, PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.HeadObject(ctx, "photos", "a", "")
	if err != nil || o.VersionID == "" || o.VersionID == "null" || o.VersionID != w.VersionID {
		t.Fatalf("HeadObject: got %+v (%v), want the version %q of the PUT", o, err, w.VersionID)
	}
	if o, err := c.HeadObject(ctx, "photos", "a", "null"); err != nil || o.Size != 3 || o.VersionID != "null" {
		t.Fatalf("HeadObject of the null version: got %+v (%v)", o, err)
	}
	d, err := c.DeleteObject(ctx, "photos", "a", "")
	if err != nil || !d.DeleteMarker || d.VersionID == "" {
		t.Fatalf("DeleteObject: got %+v (%v)", d, err)
	}
	marker := "version " + d.VersionID + " is a delete marker"
	if _, err := c.HeadObject(ctx, "photos", "a", ""); err == nil || !strings.Contains(err.Error(), marker) {
		t.Fatalf("HeadObject of the latest marker: got %v, want %q", err, marker)
	}
	if _, err := c.GetObject(ctx, "photos", "a", GetOptions{VersionID: d.VersionID}); err == nil ||
		!strings.Contains(err.Error(), "MethodNotAllowed: "+marker) {
		t.Fatalf("GetObject of the marker by ID: got %v, want MethodNotAllowed and %q", err, marker)
	}
	page, err := c.ListObjectVersions(ctx, "photos", VersionsInput{})
	var got []string
	for _, v := range page.Versions {
		got = append(got, v.VersionID+map[bool]string{true: " marker"}[v.DeleteMarker]+map[bool]string{true: " latest"}[v.Latest])
	}
	if want := []string{d.VersionID + " marker latest", o.VersionID, "null"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("ListObjectVersions: got %v (%v), want %v", got, err, want)
	}
	if page.Versions[1].Size != 3 || page.Versions[1].ETag == "" || page.Versions[1].LastModified.IsZero() {
		t.Fatalf("a version has no size, ETag or time: %+v", page.Versions[1])
	}

	if w, err := c.CopyObject(ctx, "photos", "a", "photos", "a", false, PutOptions{SourceVersion: "null"}); err != nil ||
		w.VersionID == "" || w.VersionID == o.VersionID {
		t.Fatalf("restore of the null version: got %+v (%v), want a new version", w, err)
	}
	if got := getString(t, c, "a", ""); got != "old" {
		t.Fatalf("after the restore: got %q", got)
	}
	if d, err := c.DeleteObject(ctx, "photos", "a", d.VersionID); err != nil || !d.DeleteMarker {
		t.Fatalf("DeleteObject of the marker: got %+v (%v)", d, err)
	}

	var all []string
	for in := (VersionsInput{MaxKeys: 1}); ; {
		p, err := c.ListObjectVersions(ctx, "photos", in)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range p.Versions {
			all = append(all, v.VersionID)
		}
		if !p.Truncated {
			break
		}
		in.KeyMarker, in.VersionIDMarker = p.NextKeyMarker, p.NextVersionIDMarker
	}
	if len(all) != 3 || all[2] != "null" {
		t.Fatalf("versions in pages of 1: got %v", all)
	}
	big := bytes.Repeat([]byte("x"), PartSize+1) // CompleteMultipartUpload sends the version in a header too
	if w, err := c.Upload(ctx, "photos", "big", bytes.NewReader(big), int64(len(big)), PutOptions{}); err != nil || w.VersionID == "" {
		t.Fatalf("multipart Upload: got %+v (%v), want a version", w, err)
	}
	var e *Error
	if _, err := c.GetBucketVersioning(ctx, "nope"); !errors.As(err, &e) || e.Code != "NoSuchBucket" {
		t.Fatalf("versioning of a missing bucket: got %v", err)
	}
}

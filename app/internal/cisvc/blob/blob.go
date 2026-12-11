// Package blob opens the instance bucket for ci-svc, limited to its own
// prefix "ci/" (assumption A-06): backups, CI and every other lane share
// one bucket, each under its own prefix.
package blob

import (
	"context"
	"errors"
	"net/url"

	"gocloud.dev/blob"
	// The drivers ci-svc supports: a directory, for one-machine installs
	// and development, and any S3-compatible store.
	_ "gocloud.dev/blob/fileblob"
	_ "gocloud.dev/blob/s3blob"
)

// Prefix is ci-svc's part of the bucket. Object keys in the database are
// relative to it, never URLs, so moving to another bucket is a copy.
const Prefix = "ci/"

// Bucket is the instance bucket under Prefix.
type Bucket = blob.Bucket

// Open opens the bucket at rawURL (a gocloud.dev URL: "file:///path" or
// "s3://name?region=…&endpoint=…&use_path_style=true"; S3 credentials come
// from the standard AWS environment variables) and returns it limited to
// Prefix. Its errors never quote the URL, which may name internal hosts.
func Open(ctx context.Context, rawURL string) (*Bucket, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "file" && u.Scheme != "s3") {
		return nil, errors.New("open bucket: the URL must start with file:// or s3://")
	}
	b, err := blob.OpenBucket(ctx, withDefaults(u).String())
	if err != nil {
		return nil, errors.New("open bucket: " + u.Scheme + " bucket could not be opened; check the URL's path, name and options")
	}
	return blob.PrefixedBucket(b, Prefix), nil
}

// withDefaults adds the directory driver's safe options unless the URL
// sets them: temporary files next to the final object rather than in
// os.TempDir, whose rename into the bucket fails across mounts (a tmpfs
// /tmp and a volume, as in Compose); and the directory created if missing.
func withDefaults(u *url.URL) *url.URL {
	if u.Scheme != "file" {
		return u
	}
	out := *u
	q := out.Query()
	for _, k := range []string{"no_tmp_dir", "create_dir"} {
		if !q.Has(k) {
			q.Set(k, "true")
		}
	}
	out.RawQuery = q.Encode()
	return &out
}

// HealthKey is the small object Check reads, relative to Prefix, so it is
// ci/.healthz in the bucket.
const HealthKey = ".healthz"

// Check tells whether ci-svc can use the bucket, with only the object
// permissions it already needs on ci/* (get and put). It never lists the
// bucket: S3 credentials limited to ci/* have no s3:ListBucket. It reads
// HealthKey, and when that fails (the object is missing, which S3 reports
// as access denied without ListBucket), writes it and reads it again.
func Check(ctx context.Context, b *Bucket) error {
	if _, err := b.ReadAll(ctx, HealthKey); err == nil {
		return nil
	}
	if err := b.WriteAll(ctx, HealthKey, []byte("ci-svc\n"), nil); err != nil {
		return err
	}
	_, err := b.ReadAll(ctx, HealthKey)
	return err
}

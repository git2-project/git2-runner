//go:build integration

package artifacts

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"gocloud.dev/blob"
	"gocloud.dev/blob/s3blob"

	ciblob "github.com/git2-project/git2-runner/app/internal/cisvc/blob"
	"github.com/git2-project/git2-runner/app/internal/cisvc/testdb"
)

// seaweedImage is an S3-compatible server for the test. MinIO no longer
// publishes images; SeaweedFS is one of the stores NFR-26 names.
const seaweedImage = "chrislusf/seaweedfs:4.57"

// The test's bucket and keys. ci-svc's key may read and write objects
// under <prefix>ci/ only, and may not list: as an operator sets it up
// (git2-deploy snapshot-format.md, "ci-svc in the same bucket").
const (
	s3Bucket    = "git2"
	s3Prefix    = "inst/"
	adminKey    = "admin-key"
	adminSecret = "admin-secret"
	ciKey       = "ci-key"
	ciSecret    = "ci-secret"
	s3Config    = `{"identities": [
  {"name": "admin", "credentials": [{"accessKey": "` + adminKey + `", "secretKey": "` + adminSecret + `"}],
   "actions": ["Admin", "Read", "Write", "List", "Tagging"]},
  {"name": "ci-svc", "credentials": [{"accessKey": "` + ciKey + `", "secretKey": "` + ciSecret + `"}],
   "actions": ["Read:` + s3Bucket + `/` + s3Prefix + `ci/*", "Write:` + s3Bucket + `/` + s3Prefix + `ci/*"]}
]}`
)

// TestArtifactsOnAnS3Bucket runs ci-svc's bucket code against an
// S3-compatible server, with a key that can read and write only under
// <prefix>ci/ and cannot list (NFR-26, TC-CI-23): the health check, then
// one artifact stored, listed, downloaded and expired.
func TestArtifactsOnAnS3Bucket(t *testing.T) {
	pool := testdb.Open(t, testdb.Direct)
	ctx := t.Context()
	endpoint := startSeaweedFS(t)
	admin := adminBucket(t, endpoint)

	// ci-svc opens the bucket from its URL, with the standard AWS
	// variables for the key.
	t.Setenv("AWS_ACCESS_KEY_ID", ciKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", ciSecret)
	q := url.Values{"prefix": {s3Prefix}, "region": {"us-east-1"}, "endpoint": {endpoint}, "use_path_style": {"true"}}
	bucket, err := ciblob.Open(ctx, "s3://"+s3Bucket+"?"+q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bucket.Close() })

	// The key is as narrow as the docs say: no listing, nothing outside
	// <prefix>ci/.
	if _, err := bucket.List(nil).Next(ctx); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("ci-svc's key listed the bucket (err = %v); the test needs a key without List", err)
	}
	if err := admin.WriteAll(ctx, s3Prefix+"backups/snapshot.json", []byte("{}"), nil); err != nil {
		t.Fatal(err)
	}
	q.Del("prefix")
	whole, err := blob.OpenBucket(ctx, "s3://"+s3Bucket+"?"+q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = whole.Close() })
	if _, err := whole.ReadAll(ctx, s3Prefix+"backups/snapshot.json"); err == nil {
		t.Fatal("ci-svc's key read a backup; the test needs a key limited to <prefix>ci/")
	}

	// The health check writes its marker once, without listing.
	if err := ciblob.Check(ctx, bucket); err != nil {
		t.Fatalf("Check with a key that cannot list: %v", err)
	}
	if ok, err := admin.Exists(ctx, s3Prefix+"ci/"+ciblob.HealthKey); err != nil || !ok {
		t.Fatalf("no marker at %sci/%s (%v)", s3Prefix, ciblob.HealthKey, err)
	}
	if err := ciblob.Check(ctx, bucket); err != nil {
		t.Fatalf("Check with the marker in place: %v", err)
	}

	// One artifact, stored, listed, downloaded and expired.
	s := NewService(pool, bucket, 1<<20, slog.New(slog.DiscardHandler))
	job, _ := runningJob(t, pool, plainSpec)
	data := make([]byte, 100<<10)
	_, _ = rand.Read(data)
	sum := sha256.Sum256(data)
	a, err := s.Store(ctx, job, time.Hour, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if a.Size != int64(len(data)) || a.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("stored %+v, want %d bytes and their sha256", a, len(data))
	}
	key := s3Prefix + "ci/artifacts/" + job.String() + "/" + Name
	if ok, err := admin.Exists(ctx, key); err != nil || !ok {
		t.Fatalf("no object at %s (%v)", key, err)
	}
	if list, err := s.List(ctx, job); err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v; want the artifact", list, err)
	}
	r, _, err := s.Open(ctx, job, Name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded %d bytes (%v), want the %d stored", len(got), err, len(data))
	}

	if _, err := pool.Exec(ctx, `UPDATE ci_svc.artifacts SET expires_at = now() - interval '1 second' WHERE job_id = $1`, job); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Expire(ctx); err != nil || n < 1 {
		t.Fatalf("Expire = %d, %v; want the artifact deleted", n, err)
	}
	if ok, err := admin.Exists(ctx, key); err != nil || ok {
		t.Errorf("the expired artifact is still in the bucket (%v)", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ci_svc.artifacts WHERE job_id = $1`, job).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("expired rows left: %d, %v", rows, err)
	}
}

// startSeaweedFS runs an S3-compatible server on the Docker daemon, with
// the two keys of s3Config, and returns its endpoint. The bucket exists.
func startSeaweedFS(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Skipf("no Docker client: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
		t.Skipf("no Docker daemon: %v", err)
	}
	if _, err := cli.ImageInspect(ctx, seaweedImage); err != nil {
		resp, err := cli.ImagePull(ctx, seaweedImage, client.ImagePullOptions{})
		if err != nil {
			t.Fatalf("pull %s: %v", seaweedImage, err)
		}
		for msg, err := range resp.JSONMessages(ctx) {
			if err != nil || msg.Error != nil {
				t.Fatalf("pull %s: %v %v", seaweedImage, err, msg.Error)
			}
		}
		_ = resp.Close()
	}

	port := network.MustParsePort("8333/tcp")
	created, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: &container.Config{
			Image: seaweedImage,
			Cmd: []string{"server", "-dir=/data", "-s3", "-s3.port=8333", "-s3.config=/s3.json",
				"-master.volumeSizeLimitMB=64", "-volume.max=8"},
			ExposedPorts: network.PortSet{port: {}},
		},
		HostConfig: &container.HostConfig{
			PortBindings: network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1")}}},
		},
	})
	if err != nil {
		t.Fatalf("create the S3 server: %v", err)
	}
	t.Cleanup(func() {
		_, _ = cli.ContainerRemove(context.Background(), created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	})
	var config bytes.Buffer
	tw := tar.NewWriter(&config)
	_ = tw.WriteHeader(&tar.Header{Name: "s3.json", Mode: 0o644, Size: int64(len(s3Config))})
	_, _ = tw.Write([]byte(s3Config))
	_ = tw.Close()
	if _, err := cli.CopyToContainer(ctx, created.ID, client.CopyToContainerOptions{DestinationPath: "/", Content: &config}); err != nil {
		t.Fatalf("copy the S3 config: %v", err)
	}
	if _, err := cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatalf("start the S3 server: %v", err)
	}
	inspected, err := cli.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
	if err != nil || len(inspected.Container.NetworkSettings.Ports[port]) == 0 {
		t.Fatalf("the S3 server's port: %v", err)
	}
	endpoint := "http://" + dockerHost() + ":" + inspected.Container.NetworkSettings.Ports[port][0].HostPort

	// The server takes a few seconds to start: create the bucket until it
	// answers.
	s3c := s3Client(endpoint, adminKey, adminSecret)
	deadline := time.Now().Add(90 * time.Second)
	for {
		_, err := s3c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(s3Bucket)})
		if err == nil {
			return endpoint
		}
		if time.Now().After(deadline) {
			t.Fatalf("the S3 server never created the bucket: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// adminBucket opens the whole bucket with the admin key, to look at what
// ci-svc wrote.
func adminBucket(t *testing.T, endpoint string) *blob.Bucket {
	t.Helper()
	b, err := s3blob.OpenBucket(t.Context(), s3Client(endpoint, adminKey, adminSecret), s3Bucket, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func s3Client(endpoint, key, secret string) *s3.Client {
	return s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(key, secret, ""),
	})
}

// dockerHost is where the daemon publishes ports: DOCKER_HOST's host for
// a remote daemon (the devcontainer's Docker-in-Docker), else this machine.
func dockerHost() string {
	if u, err := url.Parse(os.Getenv("DOCKER_HOST")); err == nil && u.Scheme == "tcp" && u.Hostname() != "" {
		return u.Hostname()
	}
	return "127.0.0.1"
}

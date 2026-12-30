package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"myaws/internal/client"
)

// newS3 returns "myaws s3". cl makes the client after the flags are parsed.
func newS3(cl func() *client.Client) *cobra.Command {
	s3 := &cobra.Command{Use: "s3", Short: "Store objects in buckets"}

	mb := &cobra.Command{Use: "mb BUCKET", Short: "Make a bucket (CreateBucket)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := cl().CreateBucket(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "made bucket", args[0])
			return nil
		}}

	rb := &cobra.Command{Use: "rb BUCKET", Short: "Remove an empty bucket (DeleteBucket)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := cl().DeleteBucket(cmd.Context(), args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "removed bucket", args[0])
			return nil
		}}

	var (
		in       client.ListInput
		versions bool
	)
	ls := &cobra.Command{Use: "ls [BUCKET]", Short: "List buckets (ListBuckets), objects (ListObjectsV2) or versions (ListObjectVersions)",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch {
			case len(args) == 0 && (versions || in != client.ListInput{}):
				return errors.New("the flags of ls need a BUCKET")
			case len(args) == 0:
				return listBuckets(cmd, cl())
			case versions:
				return listVersions(cmd, cl(), args[0], client.VersionsInput{Prefix: in.Prefix, Delimiter: in.Delimiter, MaxKeys: in.MaxKeys})
			}
			return listObjects(cmd, cl(), args[0], in)
		}}
	ls.Flags().StringVar(&in.Prefix, "prefix", "", "list only keys that start with this text")
	ls.Flags().StringVar(&in.Delimiter, "delimiter", "", `roll keys up to this text into PRE lines, such as "/"`)
	ls.Flags().IntVar(&in.MaxKeys, "page-size", 0, "keys in each request (1000 at most); ls reads all pages")
	ls.Flags().BoolVar(&versions, "versions", false, "list every version and delete marker, newest first for each key")

	versioning := &cobra.Command{Use: "versioning BUCKET [enable|suspend]", Short: "Show or set the versioning of a bucket (GetBucketVersioning, PutBucketVersioning)",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			status := ""
			if len(args) == 2 {
				status = map[string]string{"enable": client.VersioningEnabled, "suspend": client.VersioningSuspended}[args[1]]
				if status == "" {
					return fmt.Errorf("%q is not enable or suspend", args[1])
				}
				if err := cl().PutBucketVersioning(cmd.Context(), args[0], status); err != nil {
					return err
				}
			} else {
				var err error
				if status, err = cl().GetBucketVersioning(cmd.Context(), args[0]); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "versioning of %s: %s\n", client.Printable(args[0]), cmp.Or(status, "never enabled"))
			return nil
		}}

	var opts client.PutOptions
	put := &cobra.Command{Use: "put FILE BUCKET/KEY", Short: "Upload a file (PutObject, or a multipart upload above 8 MiB)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, err := targetArg(args[1], filepath.Base(args[0]))
			if err != nil {
				return err
			}
			f, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer f.Close()
			fi, err := f.Stat()
			if err != nil {
				return err
			}
			if fi.IsDir() { // on Windows, a folder reads as an empty file
				return fmt.Errorf("%s is a folder: upload one file at a time", args[0])
			}
			o := opts
			o.Type = cmp.Or(o.Type, mime.TypeByExtension(filepath.Ext(args[0])))
			res, err := cl().Upload(cmd.Context(), bucket, key, f, fi.Size(), o)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "uploaded %s (%d bytes, ETag %s%s)\n", client.Printable(bucket+"/"+key), fi.Size(), res.ETag, versionText(res))
			return nil
		}}
	put.Flags().StringVar(&opts.Type, "type", "", "Content-Type (default: from the file extension)")
	put.Flags().StringToStringVar(&opts.Meta, "meta", nil, "user metadata, such as color=blue")
	conditionFlags(put, &opts)

	var copyOpts client.PutOptions
	cp := &cobra.Command{Use: "cp SOURCE_BUCKET/KEY BUCKET/KEY", Short: "Copy an object (CopyObject); no bytes move",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcBucket, srcKey, err := objectArg(args[0])
			if err != nil {
				return err
			}
			bucket, key, err := targetArg(args[1], path.Base(srcKey))
			if err != nil {
				return err
			}
			replace := cmd.Flags().Changed("type") || cmd.Flags().Changed("meta")
			res, err := cl().CopyObject(cmd.Context(), srcBucket, srcKey, bucket, key, replace, copyOpts)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "copied %s to %s (ETag %s%s)\n", client.Printable(args[0]), client.Printable(bucket+"/"+key), res.ETag, versionText(res))
			return nil
		}}
	cp.Flags().StringVar(&copyOpts.Type, "type", "", "new Content-Type; with --type or --meta, the copy gets no metadata of the source")
	cp.Flags().StringToStringVar(&copyOpts.Meta, "meta", nil, "new user metadata, such as color=blue")
	cp.Flags().StringVar(&copyOpts.SourceVersion, "version-id", "", "copy this version of the source; a copy onto its own key restores it")
	conditionFlags(cp, &copyOpts)

	var getOpts client.GetOptions
	get := &cobra.Command{Use: "get BUCKET/KEY FILE", Short: `Download an object (GetObject); FILE "-" is stdout`, Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, err := objectArg(args[0])
			if err != nil {
				return err
			}
			return download(cmd, cl(), bucket, key, getOpts, args[1])
		}}
	get.Flags().StringVar(&getOpts.Range, "range", "", "one byte range, such as bytes=0-99")
	get.Flags().StringVar(&getOpts.VersionID, "version-id", "", "download this version, not the latest one")

	var headVersion string
	head := &cobra.Command{Use: "head BUCKET[/KEY]", Short: "Show if a bucket exists (HeadBucket) or show an object (HeadObject)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, _ := strings.Cut(args[0], "/")
			if key == "" {
				if err := cl().HeadBucket(cmd.Context(), bucket); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "bucket", bucket, "exists")
				return nil
			}
			o, err := cl().HeadObject(cmd.Context(), bucket, key, headVersion)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Key:           %s\nSize:          %d\nETag:          %s\nContent-Type:  %s\nLast-Modified: %s\n",
				client.Printable(o.Key), o.Size, o.ETag, client.Printable(o.Type), o.LastModified.Local().Format(time.DateTime))
			if o.VersionID != "" {
				fmt.Fprintf(w, "Version-Id:    %s\n", client.Printable(o.VersionID))
			}
			for _, name := range slices.Sorted(maps.Keys(o.Meta)) {
				fmt.Fprintf(w, "x-amz-meta-%s: %s\n", client.Printable(name), client.Printable(o.Meta[name]))
			}
			return nil
		}}
	head.Flags().StringVar(&headVersion, "version-id", "", "show this version, not the latest one")

	var rmVersion string
	rm := &cobra.Command{Use: "rm BUCKET/KEY", Short: "Delete an object (DeleteObject); a missing key is not an error", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, err := objectArg(args[0])
			if err != nil {
				return err
			}
			d, err := cl().DeleteObject(cmd.Context(), bucket, key, rmVersion)
			if err != nil {
				return err
			}
			w, name := cmd.OutOrStdout(), client.Printable(args[0])
			switch {
			case rmVersion != "" && d.DeleteMarker:
				fmt.Fprintf(w, "deleted delete marker %s of %s\n", client.Printable(rmVersion), name)
			case rmVersion != "":
				fmt.Fprintf(w, "deleted version %s of %s\n", client.Printable(rmVersion), name)
			case d.DeleteMarker:
				fmt.Fprintf(w, "added delete marker %s to %s; the old versions stay\n", client.Printable(d.VersionID), name)
			default:
				fmt.Fprintln(w, "deleted", name)
			}
			return nil
		}}
	rm.Flags().StringVar(&rmVersion, "version-id", "", "delete this version for good; a delete marker is a version too")

	s3.AddCommand(mb, rb, ls, versioning, put, cp, get, head, rm)
	return s3
}

func listBuckets(cmd *cobra.Command, c *client.Client) error {
	bs, err := c.ListBuckets(cmd.Context())
	if err != nil {
		return err
	}
	for _, b := range bs {
		fmt.Fprintf(cmd.OutOrStdout(), "%s  %s\n", b.Created.Local().Format(time.DateTime), client.Printable(b.Name))
	}
	return nil
}

// listObjects prints every page: the client returns one page, and the CLI follows NextToken.
func listObjects(cmd *cobra.Command, c *client.Client, bucket string, in client.ListInput) error {
	w := cmd.OutOrStdout()
	for {
		page, err := c.ListObjects(cmd.Context(), bucket, in)
		if err != nil {
			return err
		}
		for _, p := range page.Prefixes {
			fmt.Fprintf(w, "%19s %10s  %s\n", "", "PRE", client.Printable(p))
		}
		for _, o := range page.Objects {
			fmt.Fprintf(w, "%s %10d  %s\n", o.LastModified.Local().Format(time.DateTime), o.Size, client.Printable(o.Key))
		}
		if page.NextToken == "" {
			return nil
		}
		in.Token = page.NextToken
	}
}

// listVersions prints every page, newest version first for each key; a delete marker has no size.
func listVersions(cmd *cobra.Command, c *client.Client, bucket string, in client.VersionsInput) error {
	w := cmd.OutOrStdout()
	for {
		page, err := c.ListObjectVersions(cmd.Context(), bucket, in)
		if err != nil {
			return err
		}
		for _, p := range page.Prefixes {
			fmt.Fprintf(w, "%19s %10s  %s\n", "", "PRE", client.Printable(p))
		}
		for _, v := range page.Versions {
			size, latest := strconv.FormatInt(v.Size, 10), ""
			if v.DeleteMarker {
				size = "MARKER"
			}
			if v.Latest {
				latest = "latest"
			}
			fmt.Fprintf(w, "%s %10s  %-8s  %-6s  %s\n", v.LastModified.Local().Format(time.DateTime), size,
				client.Printable(v.VersionID), latest, client.Printable(v.Key))
		}
		if !page.Truncated {
			return nil
		}
		in.KeyMarker, in.VersionIDMarker = page.NextKeyMarker, page.NextVersionIDMarker
	}
}

// versionText is ", version ID" when the bucket has versioning, as S3 then names each new version.
func versionText(w client.Written) string {
	if w.VersionID == "" {
		return ""
	}
	return ", version " + client.Printable(w.VersionID)
}

func download(cmd *cobra.Command, c *client.Client, bucket, key string, opts client.GetOptions, file string) error {
	if file == "-" {
		body, err := c.GetObject(cmd.Context(), bucket, key, opts)
		if err != nil {
			return err
		}
		defer body.Close()
		_, err = io.Copy(cmd.OutOrStdout(), body)
		return err
	}
	n, err := c.Download(cmd.Context(), bucket, key, file, true, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "downloaded %s/%s to %s (%d bytes)\n", bucket, client.Printable(key), client.Printable(file), n)
	return nil
}

// conditionFlags adds the conditional-write flags of a command that writes an object.
func conditionFlags(cmd *cobra.Command, opts *client.PutOptions) {
	cmd.Flags().BoolVar(&opts.IfNoneMatch, "if-none-match", false, "write only if the key does not exist (If-None-Match: *)")
	cmd.Flags().StringVar(&opts.IfMatch, "if-match", "", "write only if the object has this ETag (If-Match)")
}

// targetArg is objectArg for the target of a write: one that ends in "/" gets name, as in the TUI.
func targetArg(arg, name string) (bucket, key string, err error) {
	if strings.HasSuffix(arg, "/") {
		arg += name
	}
	return objectArg(arg)
}

// objectArg splits "bucket/key"; the key keeps all later slashes.
func objectArg(arg string) (bucket, key string, err error) {
	bucket, key, _ = strings.Cut(arg, "/")
	if bucket == "" || key == "" {
		return "", "", fmt.Errorf("%q is not BUCKET/KEY", arg)
	}
	return bucket, key, nil
}

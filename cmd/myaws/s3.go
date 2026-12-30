package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"mime"
	"os"
	"path/filepath"
	"slices"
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

	var in client.ListInput
	ls := &cobra.Command{Use: "ls [BUCKET]", Short: "List buckets (ListBuckets) or objects (ListObjectsV2)", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return listBuckets(cmd, cl())
			}
			return listObjects(cmd, cl(), args[0], in)
		}}
	ls.Flags().StringVar(&in.Prefix, "prefix", "", "list only keys that start with this text")
	ls.Flags().StringVar(&in.Delimiter, "delimiter", "", `roll keys up to this text into PRE lines, such as "/"`)
	ls.Flags().IntVar(&in.MaxKeys, "page-size", 0, "keys in each request (1000 at most); ls reads all pages")

	var opts client.PutOptions
	put := &cobra.Command{Use: "put FILE BUCKET/KEY", Short: "Upload a file (PutObject, or a multipart upload above 8 MiB)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, err := objectArg(args[1])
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
			o := opts
			o.Type = cmp.Or(o.Type, mime.TypeByExtension(filepath.Ext(args[0])))
			etag, err := cl().Upload(cmd.Context(), bucket, key, f, fi.Size(), o)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "uploaded %s (%d bytes, ETag %s)\n", args[1], fi.Size(), etag)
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
			bucket, key, err := objectArg(args[1])
			if err != nil {
				return err
			}
			replace := cmd.Flags().Changed("type") || cmd.Flags().Changed("meta")
			etag, err := cl().CopyObject(cmd.Context(), srcBucket, srcKey, bucket, key, replace, copyOpts)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "copied %s to %s (ETag %s)\n", client.Printable(args[0]), client.Printable(args[1]), etag)
			return nil
		}}
	cp.Flags().StringVar(&copyOpts.Type, "type", "", "new Content-Type; with --type or --meta, the copy gets no metadata of the source")
	cp.Flags().StringToStringVar(&copyOpts.Meta, "meta", nil, "new user metadata, such as color=blue")
	conditionFlags(cp, &copyOpts)

	var rng string
	get := &cobra.Command{Use: "get BUCKET/KEY FILE", Short: `Download an object (GetObject); FILE "-" is stdout`, Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, err := objectArg(args[0])
			if err != nil {
				return err
			}
			return download(cmd, cl(), bucket, key, rng, args[1])
		}}
	get.Flags().StringVar(&rng, "range", "", "one byte range, such as bytes=0-99")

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
			o, err := cl().HeadObject(cmd.Context(), bucket, key)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Key:           %s\nSize:          %d\nETag:          %s\nContent-Type:  %s\nLast-Modified: %s\n",
				client.Printable(o.Key), o.Size, o.ETag, client.Printable(o.Type), o.LastModified.Local().Format(time.DateTime))
			for _, name := range slices.Sorted(maps.Keys(o.Meta)) {
				fmt.Fprintf(w, "x-amz-meta-%s: %s\n", client.Printable(name), client.Printable(o.Meta[name]))
			}
			return nil
		}}

	rm := &cobra.Command{Use: "rm BUCKET/KEY", Short: "Delete an object (DeleteObject); a missing key is not an error", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bucket, key, err := objectArg(args[0])
			if err != nil {
				return err
			}
			if err := cl().DeleteObject(cmd.Context(), bucket, key); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "deleted", args[0])
			return nil
		}}

	s3.AddCommand(mb, rb, ls, put, cp, get, head, rm)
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

func download(cmd *cobra.Command, c *client.Client, bucket, key, rng, file string) error {
	body, err := c.GetObject(cmd.Context(), bucket, key, rng)
	if err != nil {
		return err // before the create, so a missing key leaves no empty file
	}
	defer body.Close()
	if file == "-" {
		_, err := io.Copy(cmd.OutOrStdout(), body)
		return err
	}
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(file) // a part of the object must not look like all of it
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "downloaded %s/%s to %s (%d bytes)\n", bucket, client.Printable(key), file, n)
	return nil
}

// conditionFlags adds the conditional-write flags of a command that writes an object.
func conditionFlags(cmd *cobra.Command, opts *client.PutOptions) {
	cmd.Flags().BoolVar(&opts.IfNoneMatch, "if-none-match", false, "write only if the key does not exist (If-None-Match: *)")
	cmd.Flags().StringVar(&opts.IfMatch, "if-match", "", "write only if the object has this ETag (If-Match)")
}

// objectArg splits "bucket/key"; the key keeps all later slashes.
func objectArg(arg string) (bucket, key string, err error) {
	bucket, key, _ = strings.Cut(arg, "/")
	if bucket == "" || key == "" {
		return "", "", fmt.Errorf("%q is not BUCKET/KEY", arg)
	}
	return bucket, key, nil
}

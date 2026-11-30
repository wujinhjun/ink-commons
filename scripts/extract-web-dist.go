//go:build ignore

package main

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: extract-web-dist ARCHIVE EMPTY_STAGING_DIR")
		os.Exit(1)
	}
	if err := extractArchive(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func extractArchive(archive, staging string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()

	// Validate the complete member list before writing any files. Both passes
	// use the same parser and file descriptor.
	if err := walkArchive(file, func(*tar.Reader, *tar.Header, string) error { return nil }); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return walkArchive(file, func(reader *tar.Reader, header *tar.Header, name string) error {
		dest := filepath.Join(staging, filepath.FromSlash(name))
		if header.Typeflag == tar.TypeDir {
			return os.MkdirAll(dest, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, reader)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func walkArchive(src io.Reader, visit func(*tar.Reader, *tar.Header, string) error) error {
	reader := tar.NewReader(src)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := header.Name
		switch header.Typeflag {
		case tar.TypeDir:
			name = strings.TrimSuffix(name, "/")
		case tar.TypeReg:
		default:
			return fmt.Errorf("unsupported tar member type for %q", name)
		}
		for key := range header.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return fmt.Errorf("unsupported sparse tar member %q", name)
			}
		}
		if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
			return fmt.Errorf("invalid tar member path %q", header.Name)
		}
		if err := visit(reader, header, name); err != nil {
			return err
		}
	}
}

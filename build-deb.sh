#!/usr/bin/env bash

version="$(sed -n 's/.*Version = "\(.*\)".*/\1/p' internal/version/version.go)"
arch="${1:-amd64}"

echo "building deb for ducknetview $version ($arch)"

if ! type "dpkg-deb" > /dev/null; then
  echo "please install required build tools first (dpkg-deb)"
  exit 1
fi

case "$arch" in
  amd64)  goarch="amd64" ;;
  arm64)  goarch="arm64" ;;
  *)      echo "unsupported architecture: $arch"; exit 1 ;;
esac

project="ducknetview_${version}_${arch}"
folder_name="build/$project"
echo "creating $folder_name"
mkdir -p $folder_name
cp -r DEBIAN/ $folder_name
bin_dir="$folder_name/usr/bin"
mkdir -p $bin_dir
# Build the package, not main.go: the command is several files, and naming one
# of them silently produces no binary at all.
set -e
# Never cgo, and never a static glibc. A binary statically linked against the
# build host's glibc and calling getpwuid_r loads the *target's* NSS modules
# (libnss_systemd, on any systemd host) into a libc that does not match them,
# and dies with SIGFPE in every mode that reads the host — found on Ubuntu
# 26.04 with a package built on 24.04. Pure Go reads /etc/passwd itself, has no
# dependency on the target's libc, and is the same binary on every architecture.
CGO_ENABLED=0 GOOS=linux GOARCH=$goarch go build -ldflags "-s -w" -o ducknetview ./cmd/ducknetview
set +e

mv ducknetview $bin_dir

# Ship the man page and shell completions alongside the binary.
man_dir="$folder_name/usr/share/man/man1"
mkdir -p "$man_dir"
gzip -9 -c man/ducknetview.1 > "$man_dir/ducknetview.1.gz"

bash_dir="$folder_name/usr/share/bash-completion/completions"
mkdir -p "$bash_dir"
cp completions/ducknetview.bash "$bash_dir/ducknetview"

zsh_dir="$folder_name/usr/share/zsh/vendor-completions"
mkdir -p "$zsh_dir"
cp completions/_ducknetview "$zsh_dir/_ducknetview"

# The headless mode is only useful if there is something to start it with.
# Shipped disabled: installing a package should not start watching by itself.
unit_dir="$folder_name/lib/systemd/system"
mkdir -p "$unit_dir"
cp packaging/ducknetview.service "$unit_dir/ducknetview.service"
sed -i "s/_version_/$version/g" $folder_name/DEBIAN/control
sed -i "s/Architecture: .*/Architecture: $arch/" $folder_name/DEBIAN/control

# Installed-Size is in KiB of the installed files, so it is computed from the
# staged tree rather than hand-maintained: a hardcoded number goes stale the
# first time the binary grows.
installed_size="$(du -ks --exclude=DEBIAN "$folder_name" | cut -f1)"
sed -i "s/_installed_size_/$installed_size/" $folder_name/DEBIAN/control

cd build/ && dpkg-deb --build -Z gzip --root-owner-group $project

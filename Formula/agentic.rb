# Homebrew formula for the agentic inventory server.
#
# Status: UNVERIFIED on macOS (written and syntax-checked on Linux only).
#
# Install options:
#
#   1. From a tap (recommended once published):
#        brew tap Maisie-the-cat/agentic https://github.com/Maisie-the-cat/agentic
#        brew install agentic
#      (Homebrew finds Formula/agentic.rb in the tapped repo.)
#
#   2. HEAD build straight from this repo:
#        brew install --HEAD --build-from-source ./Formula/agentic.rb
#
#   3. Released version: once a GitHub release tarball exists, set `url`
#      to the release archive and fill in its real `sha256` (marked TODO
#      below) — do not ship the placeholder.
class Agentic < Formula
  desc "Self-hosted personal inventory server (books, DVDs, games, music)"
  homepage "https://github.com/Maisie-the-cat/agentic"
  # TODO(release): point at a real release archive and set its sha256,
  # e.g. url "https://github.com/Maisie-the-cat/agentic/archive/refs/tags/v0.1.0.tar.gz"
  url "https://github.com/Maisie-the-cat/agentic/archive/refs/tags/v0.1.0.tar.gz"
  # TODO(release): replace with the archive's real SHA-256.
  sha256 "0000000000000000000000000000000000000000000000000000000000000000"
  license "GPL-3.0-or-later" # TODO: confirm against the repo LICENSE once added
  head "https://github.com/Maisie-the-cat/agentic.git", branch: "main"

  depends_on "go" => :build

  def install
    cd "server" do
      system "go", "build", *std_go_args(ldflags: "-s -w -X main.Version=#{version}"),
             "./cmd/agentic"
    end
  end

  service do
    run [opt_bin/"agentic", "serve", "--addr", "127.0.0.1:8471"]
    keep_alive true
    log_path var/"log/agentic.log"
    error_log_path var/"log/agentic.log"
  end

  def caveats
    <<~EOS
      Data is stored in:
        ~/Library/Application Support/agentic
      (override with --data-dir).

      On first start the server prints a generated API token once.
      Generate/rotate it any time with:
        agentic token

      The server binds 127.0.0.1:8471 by default. To reach it from the
      Android app on your LAN, run it with:
        agentic serve --addr 0.0.0.0:8471
      (or edit the service definition). Only do this on a network you
      trust; the API token is the only authentication.

      Run as a background service with:
        brew services start agentic
    EOS
  end

  test do
    assert_match "agentic", shell_output("#{bin}/agentic version")
  end
end

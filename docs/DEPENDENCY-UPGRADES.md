# Dependency upgrade backlog

Current pins are deliberately conservative: a known-compatible set,
not the latest of everything. Dependabot opens weekly PRs
(`.github/dependabot.yml`); minor/patch bumps are grouped, majors
arrive individually. **Do not merge major Android stack bumps
blindly or together** — each one below needs its own PR, a green CI
run, and ideally an on-device check, because nothing in this app
has run on a physical phone yet (see README, "Status and honesty").

## Android stack (as pinned today)

| Piece | Pinned | Where |
|---|---|---|
| Gradle wrapper | 8.9 (distribution SHA-256 pinned) | `android/gradle/wrapper/gradle-wrapper.properties` |
| Android Gradle Plugin | 8.7.3 | `android/gradle/libs.versions.toml` |
| Kotlin / KSP | 2.0.21 / 2.0.21-1.0.28 | `android/gradle/libs.versions.toml` |
| Compose BOM | 2024.12.01 | `android/gradle/libs.versions.toml` |
| compile/target SDK | 35 | `android/app/build.gradle.kts`, CI SDK step |
| OkHttp / Retrofit | 4.12.0 / 2.11.0 | `android/gradle/libs.versions.toml` |
| JDK | 17 | `.github/actions/setup-android/action.yml` |

Suggested order, one PR each, checking the AGP/Gradle/Kotlin
compatibility matrix before starting:

1. **Gradle wrapper** to the minimum the target AGP requires.
   Regenerate the wrapper (`./gradlew wrapper --gradle-version …`)
   so `distributionSha256Sum` is rewritten for the new distribution
   — never hand-edit the checksum, and verify the wrapper JAR
   checksum against gradle.org/release-checksums.
2. **AGP**, with any `compileSdk` bump and the matching SDK
   platform/build-tools in `.github/actions/setup-android`.
3. **Kotlin + KSP together** (KSP versions are tied to Kotlin),
   then the Compose BOM.
4. **OkHttp** (a major bump changes APIs the Retrofit converter
   touches; check `retrofit2-kotlinx-serialization-converter`
   compatibility in the same PR or pin it back).
5. The rest (Room, CameraX, ML Kit, Coil, coroutines) as grouped
   minor/patch Dependabot PRs allow.

After each: unit tests + lint + `assembleDebug` + `assembleRelease`
green in CI, then install on a device/emulator and check barcode
scanning, Keystore token storage, mDNS discovery and the biometric
lock — the parts CI cannot exercise.

## Partial: Gradle dependency locks; verification metadata missing

Dependency locking is enabled (`lockAllConfigurations()` in both
modules) and `gradle.lockfile` files are committed, but they only
cover the debug configurations that were resolved when they were
generated — the release configurations are not locked, so a
compromised or substituted release artifact from Google
Maven/Maven Central would not be detected beyond TLS. There is
also no `gradle/verification-metadata.xml`. The wrapper
distribution itself is checksum-pinned.

Regenerating both must be done from a real, trusted build, not
hand-written:

```sh
cd android
./gradlew --write-locks assembleDebug assembleRelease testDebugUnitTest lintDebug
./gradlew --write-verification-metadata sha256 assembleDebug assembleRelease testDebugUnitTest lintDebug
./gradlew clean assembleDebug assembleRelease testDebugUnitTest lintDebug  # enforced re-check
```

Attempted 2026-12-30 in the build VM (JDK 17 + Android SDK 35
present): the Gradle daemon dies on startup there ("first result
from the daemon was empty"), the same VM limitation that stops
`testDebugUnitTest` forked executors connecting back, so the files
could not be generated or verified in that environment and were
not faked. Run the commands above on a real machine or in CI,
review the generated checksums (every artifact's checksum is being
trusted from that moment), and commit the result. Until then this
is a known gap, recorded here rather than papered over.

## Pinning: what is pinned and what still floats

Pinned: every GitHub Action to a full commit SHA (enforced by
`tools/check_docs.py`), runner images (`ubuntu-24.04`, `macos-15`,
`ubuntu-24.04-arm` — never `*-latest`), Go from `server/go.mod`,
Gradle wrapper distribution checksum, Android SDK platform/
build-tools versions, Go CI tools, and the Linux setuptools build
backend range (Dependabot pip).

Still floating, deliberately or as known gaps: apt package versions
in the Linux jobs (pinning apt versions breaks when the archive
drops them; `--no-install-recommends` limits the surface), the
Homebrew `go` dependency in the formula (no minimum-version pin is
supported there, so the formula checks the version at install), the
Temurin JDK 17 patch level from setup-java, and Gradle transitive
artifacts (verification metadata missing, above). The release SBOM
(`tools/generate_sbom.py`) lists declared dependencies only and
states these limits in the file.

## Go

- `server/go.mod` declares Go 1.26.12; CI and CodeQL read the
  version from there, and `Formula/agentic.rb` comments/checks the
  same floor. Bump all three together.
- CI tools (staticcheck v0.8.2, govulncheck v1.11.0) are pinned in
  `.github/go-tools/go.mod` so Dependabot proposes bumps; CI reads
  the versions from that file. A staticcheck major can add checks
  that fail the build — treat its PR as a code change, not a chore.

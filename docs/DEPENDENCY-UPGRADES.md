# Dependency upgrade backlog

Current pins are deliberately conservative: a known-compatible set,
not the latest of everything. Dependabot opens weekly PRs
(`.github/dependabot.yml`); minor/patch bumps are grouped, majors
arrive individually. **Do not merge major Android stack bumps
blindly or together** — each one below needs its own PR, a green CI
run, and ideally an on-device check (the phone client has run on
Samuel's device, 2026-12-30; the Wear client has not run on watch
hardware — see README, "Status and honesty"). No Android version
was bumped in Chunk P: without a JDK/Android SDK in the build VM
a bump could not be proven locally, and a blind bump that CI
happens to pass is still unproven on device, so the exact backlog
is recorded here instead.

## Android stack (as pinned today)

| Piece | Pinned | Where |
|---|---|---|
| Gradle wrapper | 9.9.4 (distribution SHA-256 pinned) | `android/gradle/wrapper/gradle-wrapper.properties` |
| Android Gradle Plugin | 9.4.1 (built-in Kotlin) | `android/gradle/libs.versions.toml` |
| Kotlin / KSP | 2.4.21 / 2.3.16 | `android/gradle/libs.versions.toml` |
| Compose BOM | 2024.12.01 | `android/gradle/libs.versions.toml` |
| compile/target SDK | 37 / 35 | `android/app/build.gradle.kts`, CI SDK step |
| OkHttp / Retrofit | 4.12.0 / 2.11.0 | `android/gradle/libs.versions.toml` |
| JDK | 17 | `.github/actions/setup-android/action.yml` |

Full catalog pins (all in `android/gradle/libs.versions.toml`):
core-ktx 1.20.0, activity-compose 1.9.3, lifecycle 2.8.7,
navigation-compose 2.10.2, Room 2.8.5, DataStore 1.1.1,
biometric 1.4.0, appcompat 1.8.0, kotlinx-serialization 1.13.0,
retrofit serialization converter 1.0.0, Coil 2.7.0, CameraX 1.4.1,
ML Kit barcode 17.3.0, coroutines 1.11.0, JUnit 4.13.2; Wear:
compose 1.4.0, tiles 1.6.2, protolayout 1.4.2, complications 1.3.0,
WorkManager 2.12.0, play-services-wearable 20.0.1. The AGP 9 /
compileSdk 37 move landed with the grouped Dependabot bump because
core-ktx 1.20 and navigation 2.10 require compileSdk 37 and
AGP 9.1+, Kotlin 2.5 requires AGP 8.8.2+ and KSP 2.3.16 requires
AGP 8.12+ — the previous AGP 8.7.3 / SDK 35 stack could not build
that group at all. Kotlin itself is held at 2.4.21, not the
group's 2.5.0: CodeQL's java-kotlin extractor supports only
Kotlin below 2.4.30, and keeping Kotlin CodeQL coverage matters
more than the newer compiler. Dependabot ignores Kotlin
>= 2.4.30 until a CodeQL bundle supports it; remove that ignore
and bump Kotlin in the same PR when it does. Compose BOM, activity/lifecycle, DataStore,
Coil, CameraX and ML Kit remain on their older pins. Target versions are
deliberately not listed here: they move, and Dependabot's PRs
(with a 7-day cooldown, security updates exempt) are the source
of what is current when each bump is attempted.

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

Attempted 2026-12-30 in the build VM: the Gradle daemon dies on
startup there ("first result from the daemon was empty"), and the
Chunk P environment had no JDK at all, so the files could not be
generated or verified locally and were not faked.

Generation route now in tree: `.github/workflows/gradle-locks.yml`
(manual `workflow_dispatch`, no signing secrets, no caches) runs
exactly the commands above on a GitHub runner, clean-rebuilds
under the generated files, and uploads the lockfiles +
`verification-metadata.xml` as a 14-day artifact. It does not
commit: download the artifact, review the diff (every checksum
is trusted from the moment it lands, so auto-committing would
make a compromised dependency self-certifying), and land it in a
normal PR. The workflow is unverified until its first run after
merge (dispatch workflows only exist on the default branch).
Until that PR lands, this remains a known gap.

The release SBOM (`tools/generate_sbom.py`) now lists the
transitive artifacts from these lockfiles with their exact
versions and configurations, so its Android coverage is exactly
as good -- and only as good -- as the locks: debug
configurations, licences NOASSERTION (the lockfiles carry no
licence metadata).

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
artifacts (verification metadata missing, above). Dependabot
proposals carry a 7-day cooldown (security updates exempt).
Release provenance is cryptographic as of Chunk P: the release
job runs `actions/attest` (Sigstore-signed SLSA provenance + SBOM
attestation over the exact uploaded bytes; verify with
`gh attestation verify <file> --repo Maisie-the-cat/agentic`),
unverified until the first real tag runs it.

## Go

- `server/go.mod` declares Go 1.26.12; CI and CodeQL read the
  version from there, and `Formula/agentic.rb` comments/checks the
  same floor. Bump all three together.
- CI tools (staticcheck v0.8.2, govulncheck v1.11.0) are pinned in
  `.github/go-tools/go.mod` so Dependabot proposes bumps; CI reads
  the versions from that file. A staticcheck major can add checks
  that fail the build — treat its PR as a code change, not a chore.

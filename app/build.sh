#!/usr/bin/env bash
# Build the signed Android app. Raise versionCode in app/build.gradle for every release, so phones offer the update.
set -euo pipefail
cd "$(dirname "$0")"
# Java, Gradle and the Android SDK: where VAULT_TOOLCHAIN (or deploy.env beside V-alt) says.
[ -z "${VAULT_TOOLCHAIN:-}" ] && [ -f ../deploy.env ] && VAULT_TOOLCHAIN=$(. ../deploy.env && echo "${VAULT_TOOLCHAIN:-}")
T="${VAULT_TOOLCHAIN:?Set VAULT_TOOLCHAIN (in deploy.env) to the folder holding jdk17, gradle-home and android-sdk}"
export JAVA_HOME="$T/jdk17/Contents/Home" GRADLE_USER_HOME="$T/gradle-home" ANDROID_HOME="$T/android-sdk"
[ -f signing.properties ] || { echo "signing.properties is missing: copy signing.properties.example and fill in your release key (see docs/INSTALL.md)." >&2; exit 1; }
# This NAS's address, if deploy.env beside V-alt has it, so the app opens straight onto it.
SERVER=""
[ -f ../deploy.env ] && SERVER=$(. ../deploy.env && [ -n "${HOST:-}" ] && echo "https://$HOST/")
# Android's checker first: a call that older phones and TVs (back to Android 8) don't have fails the build here,
# rather than crashing V-alt on them.
./gradlew --no-daemon -q lintRelease
./gradlew --no-daemon -q assembleRelease -PvaltServer="$SERVER"
ls -l app/build/outputs/apk/release/app-arm64-v8a-release.apk app/build/outputs/apk/release/app-armeabi-v7a-release.apk

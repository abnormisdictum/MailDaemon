#!/bin/sh
# Runs the instrumented tests on a running emulator and keeps their
# screenshots in shots/ (Gradle's connected tests would uninstall the app,
# and its files with it, before they could be copied).
set -u
./gradlew --no-daemon installDebug installDebugAndroidTest || exit 1
out=$(adb shell am instrument -w -r io.github.abnormisdictum.maildaemon.debug.test/androidx.test.runner.AndroidJUnitRunner)
echo "$out" | grep -E "INSTRUMENTATION_STATUS: (test|stack)=|INSTRUMENTATION_STATUS_CODE|OK \(|FAILURES|Tests run|INSTRUMENTATION_FAILED|shortMsg" | head -200
mkdir -p shots
adb pull /sdcard/Android/data/io.github.abnormisdictum.maildaemon.debug/files/shots/. shots/ || true
echo "$out" | grep -q "^OK (" || { echo "Instrumented tests failed"; exit 1; }

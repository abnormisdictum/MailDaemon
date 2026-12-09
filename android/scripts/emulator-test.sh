#!/bin/sh
# Runs the instrumented tests on a running emulator and keeps their
# screenshots in shots/ (Gradle's connected tests would uninstall the app,
# and its files with it, before they could be copied).
set -u
./gradlew --no-daemon installDebug installDebugAndroidTest || exit 1
adb logcat -c
out=$(adb shell am instrument -w -r io.github.abnormisdictum.maildaemon.debug.test/androidx.test.runner.AndroidJUnitRunner)
echo "$out" | grep -vE "^INSTRUMENTATION_STATUS: (class|current|id|numtests)=|^\s+at (androidx|org\.junit|java|android|kotlin)" | head -300
mkdir -p shots
adb pull /sdcard/Android/data/io.github.abnormisdictum.maildaemon.debug/files/shots/. shots/ || true
echo "$out" | grep -q "^OK (" || {
  echo "--- crash log ---"
  adb logcat -d -b crash | head -80
  adb logcat -d -s AndroidRuntime:E | head -80
  echo "Instrumented tests failed"
  exit 1
}

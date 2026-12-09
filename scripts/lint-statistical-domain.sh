#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

status=0
LC_ALL=C grep -Ein 'rule|sub-?minds?|(^|[^[:alnum:]_])notes?([^[:alnum:]_]|$)|wake|holdout|session|cluster|agent|stimul' \
  internal/subconscious/sampler.go \
  internal/subconscious/design.go \
  internal/subconscious/density.go \
  internal/subconscious/multilevel.go \
  internal/subconscious/logistic.go \
  internal/subconscious/bootstrap.go \
  internal/subconscious/guard.go \
  internal/subconscious/audit.go \
  internal/subconscious/sensitivity.go \
  internal/subconscious/power.go \
  internal/subconscious/calibrate.go || status=$?

case "$status" in
  1) exit 0 ;;
  0) echo 'Statistical modules must not contain product vocabulary.' >&2; exit 1 ;;
  *) exit "$status" ;;
esac

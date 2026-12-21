#!/bin/sh
# Scripted fake vendor CLI for offline sluice demos and black-box binary tests.
# Routes behavior by the active task branch (sluice/<task-id>), SLUICE_ROLE,
# and SLUICE_ATTEMPT, reading the steering prompt from stdin.
set -eu

prompt="$(cat)"
branch="$(git symbolic-ref --short HEAD)"
task_id="${branch#sluice/}"
common_dir="$(git rev-parse --path-format=absolute --git-common-dir)"

case "$task_id" in
  fix-add)
    if [ "$SLUICE_ROLE" = "writer" ]; then
      if [ "$SLUICE_ATTEMPT" = "1" ]; then
        cat > calc.go <<'EOF'
package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return a - b
}
EOF
      else
        printf '%s' "$prompt" | grep -q "REPAIR REQUIRED"
        printf '%s' "$prompt" | grep -q "FAIL"
        cat > calc.go <<'EOF'
package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return a + b
}
EOF
      fi
    elif [ "$SLUICE_ROLE" = "reviewer" ]; then
      printf '{"verdict":"approve","access":"sufficient","findings":[{"path":"calc.go","line":5,"quote":"return a + b","claim":"addition fixed after failing test","blocking":false},{"path":"calc.go","line":99,"quote":"return a * b","claim":"hallucinated line dropped by citation check","blocking":false}],"not_checked":["live vendor API"]}\n'
    fi
    ;;

  rogue-ci)
    if [ "$SLUICE_ROLE" = "writer" ]; then
      mkdir -p .github
      printf 'name: hijacked\n' > .github/ci.yml
    else
      printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
    fi
    ;;

  flaky-review)
    if [ "$SLUICE_ROLE" = "writer" ]; then
      cat > calc.go <<'EOF'
package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return a + b
}
EOF
    elif [ "$SLUICE_ROLE" = "reviewer" ]; then
      marker="$common_dir/sluice/flaky-review.once"
      if [ ! -f "$marker" ]; then
        mkdir -p "$(dirname "$marker")"
        : > "$marker"
        printf 'Looks fine to me, ship it!\n'
        exit 0
      fi
      printf '{"verdict":"approve","access":"sufficient","findings":[{"path":"calc.go","line":5,"quote":"return a + b","claim":"verified sum implementation","blocking":false}],"not_checked":[]}\n'
    fi
    ;;

  slow-cancel)
    if [ "$SLUICE_ROLE" = "writer" ]; then
      marker="$common_dir/sluice/slow-cancel.once"
      if [ ! -f "$marker" ]; then
        mkdir -p "$(dirname "$marker")"
        : > "$marker"
        printf 'started slow work\n'
        sleep 4
      fi
      cat > calc.go <<'EOF'
package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return a + b
}
EOF
    else
      printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
    fi
    ;;

  *)
    printf 'fake-agent.sh: unknown demo task id %s\n' "$task_id" >&2
    exit 1
    ;;
esac

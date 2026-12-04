# Obscura public-page tasks

Set `WEBAUTO_SKILL_DIR` to the directory containing the loaded `SKILL.md`. Run the helper once when the task selects Obscura. It resolves the latest stable [official release](https://github.com/h4ckf0r0day/obscura/releases/latest), reuses its managed installation when present, and verifies new archives against GitHub's SHA-256 before publishing them. It needs Python 3.9+ and a supported macOS or glibc Linux host. The binaries live under `webauto/obscura` in the user's XDG data directory, which defaults to `~/.local/share`.

```sh
obscura_bin=$(python3 "$WEBAUTO_SKILL_DIR/scripts/ensure-obscura.py") || exit
env -u OBSCURA_STORAGE_DIR "$obscura_bin" fetch --quiet --timeout 30 \
  --eval 'document.title' --screenshot "$webauto_png" "$webauto_url"
```

Use a single public URL and a task-owned destination. Use `--dump markdown`, `--dump links`, or a bounded `--eval` for explicitly selected public-page extraction. When capturing a PNG, the CLI can wrap the evaluation result in an `evaluation` field in its JSON output. Verify the page content and check required text in the image from the same invocation. Missing glyphs are a rendering compatibility issue. Use temporary storage for screenshots that the user did not ask to retain.

If setup fails, report the cause. When the user has delegated engine selection, use an available engine that meets the task. For rendering issues, follow the main skill's engine-switch rules.

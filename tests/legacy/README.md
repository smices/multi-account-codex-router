# 历史版本回归

这里保留原有 Python 路由器的测试。需要核对迁移前的行为时，在包含历史提交的完整 Git 仓库中运行 `bash tests/legacy/run.sh`。脚本需要 Python 3.11 或更新版本，在临时目录还原旧程序并运行历史用例。当前更新脚本的兼容性测试单独保留在 `tests/test_update.py`。

当前 Go 程序通过 `scripts/verify full` 验证。历史版本测试结果仅用于比较。

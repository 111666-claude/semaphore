# alerts — zone index

Alert/notification subsystem state: the project-alerts rewrite (server channels,
per-project alerts, e-mail, PR #4272) and changes to the legacy global-config
channel stack (`services/tasks/alert.go`).

| When you need it | Read |
| --- | --- |
| Returning to PR #4272 (`feat/project-alerts`): agreed design and what is still unpushed in the docs submodule | `pr-4272-state.md` |
| Changing or debugging the per-run **Silent alerts** option (`silent` on task / schedule / integration params), the shared `shouldSkipStatusAlert` gate, its audit fields, or the manual/API/schedule/remote-runner wiring | `per-run-silent-alerts.md` |

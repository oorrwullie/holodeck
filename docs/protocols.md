# Holodeck Protocols

These protocols govern operators and agents using Holodeck. They do not grant authority or replace server-enforced policy.

1. **Safety protocols remain active.** Occupants cannot disable or weaken isolation, bypass limits, or alter their own grants. Stop and report an incompatible workload.
2. **Authority stays outside.** Administrators select immutable profiles and grant individual actions. Never introduce host sockets, credentials, unauthorized mounts, external networking or privilege escalation.
3. **Bound every execution.** Respect CPU, memory, PID, disk, network, time, output and aggregate concurrency ceilings. Use native isolated services where practical; container-capable workloads require a separately reviewed isolated runtime, not untrusted Compose against the host daemon.
4. **Separate workspace and sandbox lifecycles.** Preserve authorized durable source checkpoints independently of disposable execution resources. Quarantine uncertain or suspicious resources; never silently replay uncertain execution or overwrite unrelated state.
5. **Develop with Jujutsu.** The target development workflow uses pinned jj for local change management, working-copy checkpoints and operation-history recovery. Git acquisition, remote synchronization and publication belong to the trusted external consumer. A local Git backend used by jj is not permission to use remote Git operations.
6. **Preserve provenance.** Select exact input commit/tree identities, verify checkpoint digests and use reviewed sealed dependencies. Never import credentials, remote configuration or unnecessary history.
7. **Export and verify.** Use authorized transfer/checkpoint mechanisms. Review candidate changes and independent validation evidence before external publication. Jujutsu operation recovery is not a substitute for durable filesystem checkpoints or independent evidence.
8. **Orient before acting.** Read these protocols and the applicable workspace and capability contracts. If a required capability is missing, report the blocker rather than bypassing it.

## Transition

The existing project onboarding implementation still restores a shallow Git repository and documents local Git operations. Jujutsu 0.48.0 was the version used in the prior disposable development experiment; production image integration, initialization, export compatibility and acceptance remain pending. Do not advertise existing profiles as Jujutsu-enabled or silently fall back to Git development. Existing fixed validation helpers may use Git internally to verify source identities; they are not interactive development workflows.

See [architecture](architecture.md), [workspace semantics](workspaces.md), [project development](project-development.md), and [MCP](mcp.md).

## Behavior before components

Every development increment should be driven by an observable, useful behavior. Tests establish confidence in that behavior; they are not the product. Prefer the smallest complete, usable capability over a collection of individually complete components. Define the real consumer workflow first, implement only what it requires, and demonstrate it end to end. Existing security, independent verification and deployment authorization requirements remain in force.

## Product behavior drives development

Desired useful product behavior drives development; tests confirm that behavior, not drive development. Design and implement the smallest complete consumer workflow, then establish confidence through automated verification and actual use. Passing tests alone does not establish usability. All existing security and verification requirements remain.

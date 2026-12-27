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

9. **Use the shared gateway.** ChatGPT accesses self-hosted capabilities through the existing owner-private McDonald’s Cupcake Party Site and installed MCP plugin. Add namespaced adapters with independent upstream grants and credentials; never create additional Sites or plugins, change audience, or remove other integrations without explicit authorization.

## Transition

The new project runner restores an exact shallow repository, initializes pinned Jujutsu 0.48.0 in the versioned workspace profile, and supports candidate bundle and checkpoint export through reviewed compatibility helpers. Local shallow-checkpoint behavior has been verified; physical host and live agent acceptance remain pending. Older profiles are not Jujutsu-enabled. Do not advertise existing profiles as Jujutsu-enabled or silently fall back to Git development. Existing fixed validation helpers may use Git internally to verify source identities; they are not interactive development workflows.

See [architecture](architecture.md), [workspace semantics](workspaces.md), [project development](project-development.md), and [MCP](mcp.md).

## Product behavior drives development

Desired useful product behavior drives development; tests confirm that behavior, not drive development. Define the real consumer workflow, implement the smallest complete, usable capability, and establish confidence through automated verification and actual use. Passing tests alone does not establish usability. All existing security, independent verification and deployment authorization requirements remain in force.

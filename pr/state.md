**State of the project calls, 2 January 05:06 UTC.** Everything that I have is on GitHub; the pod's disk holds nothing else of mine.

| Branch | Head | What it holds |
|---|---|---|
| `INFRA-10582/project-reads-build` | `c8efae0f604fa6c363b6710a44fcc9bd66b78da9` | The three reads, on the mount's `dae764a195fc` and the kit of INFRA-10463. |
| `INFRA-10582/project-callers-build` | `24b96728fa296f5526fa5a9b01333a8ca4030fa5` | The daemon's calls and `legion rank-readers`, half done. A subagent goes on with them. |
| `INFRA-10582/project-builder-notes` | `a7b8d8cc2826a8ca66f7cd08fe8c84c64990c21a` | The scripts for the build cluster and the draft of the pull request's body. |

**Cluster runs:** `reads1` (`20270102T045216Z-cfbc3063d337-9be6`) failed: the server refused to start, because `/admission-block` names a project in its path and had the sight class of the old list. `c8efae0f` repairs that. `reads2` (Job `legion-rt-5lqz9`) tests the repair now.

**Access at `/admission-block` is that of the old list:** both refuse a limited member with `403 RESTRICTED_MEMBER` (corrected after the architect's answer below).

**Next:** repair what `reads2` shows, join the newest mount and kit, and open the pull request from `legion/INFRA-10582.project-calls`.

package commentcmd

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func TestEveryLeafRegistersWithTheFrameAndPassesTheDeclarationCheck(t *testing.T) {
	program := dispatchcli.NewProgram(func(string) string { return "" }, dispatchcli.Stdio{}, tools.All(), Add)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"message"}, {"edit-message"}, {"delete-message"}, {"send-to-agent"}} {
		cmd, _, err := program.Root.Find(path)
		if err != nil || cmd.Name() != path[len(path)-1] || !cmd.Hidden {
			t.Errorf("dispatch %v: found %v, hidden %v, err %v", path, cmd.Name(), cmd.Hidden, err)
		}
	}
}

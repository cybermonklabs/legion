package main
import (
 "fmt"
 "os"
 "strings"
 "github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)
func main() {
 root:=os.Args[1]
 cases:=[]contractstore.Change{
  {Table:"contract_proof_unused_table_7373",Column:"contract_proof_unused_column_7373",Kind:"dropped"},
  {Table:"artifacts",Column:"issue_key",Kind:"dropped"},
  {Table:"definitions",Column:"id",Kind:"dropped"},
 }
 for _,c:=range cases {
  uses,err:=contractstore.SourceUses(os.DirFS(root),[]contractstore.Change{c})
  fmt.Printf("SOURCE_SMOKE target=%s uses=%d error=%v\n",c.Target(),len(uses),err)
  for _,u:=range uses {fmt.Printf("SOURCE_USE %s %s\n",u.Source,u.Change.Target())}
  switch c.Table {
  case "contract_proof_unused_table_7373":
   if err!=nil && (!strings.Contains(err.Error(), "cannot verify "+c.Target()) || !strings.Contains(err.Error(), ".go:")) {os.Exit(1)}
  default:
   if err==nil {fmt.Fprintln(os.Stderr,"runtime-built production source was not refused");os.Exit(1)}
  }
 }
}

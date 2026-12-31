#!/usr/bin/env bash
# goall.sh <head> <suffix>: everything at the head, launched one after another so that the pod can keep up. Prints each run's end.
G=$(cd "$(dirname "$0")" && pwd); H=$1; x=$2; B=$(cut -d' ' -f2 $G/head); O=6b449e9317b6b7a4e9434a8d65bc24e9eafd5151
go() { "$@" & sleep 70; }
for k in bus cmd ob1 ob2 late his1 his2; do go bash $G/goctl.sh $H $k $x; done
for k in outbox-race outbox-plain rest cmd extra; do go bash $G/gopos.sh $H $k $x; done
go bash $G/goroll.sh $H $B $x
go bash $G/golabels.sh $H $B $x
go bash $G/gos4.sh $H $B $x
go bash $G/godrive.sh $H $O $x-old-listener batched-old-listener roll 20 1 '' listener-old
go bash $G/godrive.sh $H $O $x-new-form batched-new-listener-new-form roll 20 1 on listener-new /work/tmp/broker-new
go bash $G/godrive.sh $B $O $x-base-new-form base-new-listener-new-form roll 20 1 on listener-new /work/tmp/broker-new # the control: without this change each copy to a session goes alone, so 'a few batches' has to be BAD for the routed issue
wait; date -u +%T

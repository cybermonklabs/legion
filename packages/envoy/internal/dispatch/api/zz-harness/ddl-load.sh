#!/usr/bin/env bash
set -u
url=postgres://postgres:dispatch@127.0.0.1:43061/postgres?sslmode=disable
name=zz_cutratio_load_$$
while true; do psql "$url" -qc "create database $name" >/dev/null 2>&1; psql "$url" -qc "drop database if exists $name" >/dev/null 2>&1; done

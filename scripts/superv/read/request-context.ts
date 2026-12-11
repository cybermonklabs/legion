import { AsyncLocalStorage } from 'node:async_hooks';

export interface RequestContext {runId:string;issue?:string}
export const requestContext=new AsyncLocalStorage<RequestContext>();

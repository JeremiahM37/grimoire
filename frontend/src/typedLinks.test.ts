import test from 'node:test';
import assert from 'node:assert/strict';
import {typedLinks} from './typedLinks';

test('typed links allow local sites and web URLs while dropping executable and ambiguous URLs',()=>{
  assert.deepEqual(typedLinks({site:'/sites/dashboard/',pr:'https://github.com/acme/app/pull/1',script:'javascript:alert(1)',remote:'//evil.test',slash:'/\\evil.test',control:'/\nevil',noturl:42}),[
    {type:'pr',url:'https://github.com/acme/app/pull/1'}, {type:'site',url:'/sites/dashboard/'}
  ]);
  assert.deepEqual(typedLinks('links'),[]);
});

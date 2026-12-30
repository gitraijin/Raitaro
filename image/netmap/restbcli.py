#!/usr/bin/python3 -u
"""Read-only Bitcoin backend for lightningd over Core's REST interface (no
password, nothing can be sent). Only for making the network map."""
import sys,json,http.client,time,os
PORT=int(os.environ.get("REST_PORT","18332")); con=None; n={"block":0,"utxo":0}; t0=time.time()
def get(path,binary=False):
    global con
    for i in range(30):
        try:
            if con is None: con=http.client.HTTPConnection("127.0.0.1",PORT,timeout=60)
            con.request("GET","/rest/"+path); r=con.getresponse(); d=r.read()
            if r.status==404: return None
            if r.status!=200: raise OSError(r.status)
            return d if binary else json.loads(d)
        except (OSError,http.client.HTTPException):
            con=None; time.sleep(min(1+i,10))
    raise SystemExit("REST is gone")
def log(s): out({"jsonrpc":"2.0","method":"log","params":{"level":"info","message":s}})
def out(o): sys.stdout.write(json.dumps(o)+"\n\n"); sys.stdout.flush()
def par(p,names): return p if isinstance(p,dict) else dict(zip(names,p))
def do(m,p):
    if m=="getmanifest": return {"options":[],"rpcmethods":[{"name":x,"usage":u,"description":x} for x,u in (("getchaininfo","[last_height]"),("estimatefees",""),("getrawblockbyheight","height"),("getutxout","txid vout"),("sendrawtransaction","tx [allowhighfees]"))],"subscriptions":[],"hooks":[],"dynamic":False}
    if m=="init": return {}
    if m=="getchaininfo":
        c=get("chaininfo.json"); return {"chain":c["chain"],"headercount":c["headers"],"blockcount":c["blocks"],"ibd":False}
    if m=="estimatefees": return {"feerate_floor":253,"feerates":[{"blocks":b,"feerate":1000} for b in (2,6,12,100)]}
    if m=="getrawblockbyheight":
        h=get(f"blockhashbyheight/{int(par(p,['height'])['height'])}.hex",True)
        if not h: return {"blockhash":None,"block":None}
        h=h.decode().strip(); b=get(f"block/{h}.hex",True); n["block"]+=1
        if n["block"]%200==0: log(f"map: {n['block']} blocks, {n['utxo']} outputs, {time.time()-t0:.0f} s")
        time.sleep(0.01) # leave the other machine room
        return {"blockhash":h,"block":b.decode().strip()}
    if m=="getutxout":
        q=par(p,["txid","vout"]); n["utxo"]+=1
        u=get(f"getutxos/{q['txid']}-{int(q['vout'])}.json")["utxos"]
        return {"amount":round(u[0]["value"]*1e8),"script":u[0]["scriptPubKey"]["hex"]} if u else {"amount":None,"script":None}
    if m=="sendrawtransaction": return {"success":False,"errmsg":"read-only"}
buf=""
for line in sys.stdin:
    buf+=line
    if line.strip() and not buf.rstrip().endswith("}"): continue
    if not buf.strip(): buf=""; continue
    try: r=json.loads(buf)
    except ValueError: continue
    buf=""
    if "id" not in r: continue
    try: out({"jsonrpc":"2.0","id":r["id"],"result":do(r["method"],r.get("params") or {})})
    except Exception as e: out({"jsonrpc":"2.0","id":r["id"],"error":{"code":-1,"message":repr(e)}})
